//go:build linux

package mux

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

func branchTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func branchTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func workflowBranchFixture(t *testing.T, format string) (string, domain.WorkflowPlan, domain.WorkflowDelivery, domain.WorkflowAcceptanceReceipt) {
	t.Helper()
	root := t.TempDir()
	branchTestGit(t, root, "init", "-q", "--template=", "--object-format="+format)
	branchTestFile(t, filepath.Join(root, "source.txt"), "original\n")
	branchTestGit(t, root, "add", "source.txt")
	branchTestGit(t, root, "commit", "-qm", "base")
	base := branchTestGit(t, root, "rev-parse", "HEAD")
	binding := domain.ProjectBinding{ProjectID: "test", Name: "Fixture", InitialCommit: base, ControlAddr: "127.0.0.1:7777"}
	raw, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	branchTestFile(t, filepath.Join(root, ".git", project.BindingFile), string(raw))
	spec, digest, err := (domain.WorkflowPlanSpec{Goal: "edit source", BaseCommit: base, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{{IssueKey: "docs", Role: "worker", Title: "write docs", WritePaths: []string{"docs"}},
			{IssueKey: "edit", Role: "worker", Title: "edit source", WritePaths: []string{"source.txt"}}}}).Freeze()
	if err != nil {
		t.Fatal(err)
	}
	plan := domain.WorkflowPlan{ProjectID: binding.ProjectID, Revision: 2, Digest: digest, Status: "approved", Spec: spec}
	d := domain.WorkflowDelivery{ProjectID: plan.ProjectID, PlanRevision: plan.Revision, PlanDigest: digest, BaseCommit: base,
		IssueID: "issue", IssueKey: "edit", RunID: "run", Attempt: 1, DeliveryID: "delivery", Current: true, IssueStatus: "awaiting_accept"}
	d.PatchText = "diff --git a/source.txt b/source.txt\n--- a/source.txt\n+++ b/source.txt\n@@ -1 +1 @@\n-original\n+approved\n"
	d.Summary, d.Checks = "update", []domain.WorkflowCheckResult{}
	d.PatchSHA, d.DeliveryDigest, err = d.Digests()
	if err != nil {
		t.Fatal(err)
	}
	r := domain.WorkflowAcceptanceReceipt{ProjectID: plan.ProjectID, PlanRevision: plan.Revision, PlanDigest: digest,
		IssueID: d.IssueID, RunID: d.RunID, Attempt: d.Attempt, DeliveryID: d.DeliveryID, DeliveryDigest: d.DeliveryDigest,
		AcceptedBy: "owner", AcceptedAt: time.Unix(1700000000, 123000).UTC()}
	return root, plan, d, r
}

func TestWorkflowBranchFrozenBaseAndReplay(t *testing.T) {
	root, plan, d, r := workflowBranchFixture(t, "sha256")
	linked := filepath.Join(t.TempDir(), "linked repo ")
	branchTestGit(t, root, "worktree", "add", "--detach", linked, d.BaseCommit)
	git := func(args ...string) string { t.Helper(); return branchTestGit(t, linked, args...) }
	source := filepath.Join(linked, "source.txt")
	branchTestFile(t, source, "new HEAD\n")
	git("commit", "-am", "moved")
	head := git("rev-parse", "HEAD")
	branchTestFile(t, source, "staged\n")
	git("add", "source.txt")
	branchTestFile(t, source, "unstaged\n")
	nested := filepath.Join(linked, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	index := git("rev-parse", "--path-format=absolute", "--git-path", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	hooks := t.TempDir()
	marker := filepath.Join(hooks, "executed")
	for _, hook := range []string{"reference-transaction", "post-index-change", "post-commit"} {
		if err := os.WriteFile(filepath.Join(hooks, hook), []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	git("config", "core.hooksPath", hooks)
	git("config", "commit.gpgSign", "true")
	t.Setenv("GIT_INDEX_FILE", index)
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "wrong"))
	t.Setenv("GIT_OBJECT_DIRECTORY", t.TempDir())
	t.Setenv("GIT_AUTHOR_DATE", "invalid")
	want := "bean/workflow/" + domain.Hash([]byte(d.ProjectID+"\x00"+d.DeliveryID+"\x00"+d.DeliveryDigest))
	repo, err := workflowBranchRepository(t.Context(), nested)
	if err != nil {
		t.Fatal(err)
	}
	save, err := prepareWorkflowBranch(t.Context(), repo, plan, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := save(domain.WorkflowAcceptanceReceipt{}); err == nil {
		t.Fatal("accepted an empty receipt")
	}
	if got := git("for-each-ref", "refs/heads/bean"); got != "" {
		t.Fatalf("premature branch: %s", got)
	}
	landed, err := save(r)
	if err != nil || landed.Mode != DeliveryBranch || landed.Branch != want {
		t.Fatalf("save: %+v, %v", landed, err)
	}
	ref := "refs/heads/" + want
	commit := git("rev-parse", ref)
	if git("rev-parse", ref+"^") != d.BaseCommit || git("show", ref+":source.txt") != "approved" {
		t.Fatal("wrong parent or content")
	}
	if git("show", "-s", "--format=%an %at", ref) != "BeanAgent 1700000000" {
		t.Fatal("not bound to receipt time")
	}
	save, err = prepareWorkflowBranch(t.Context(), repo, plan, d)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := save(r); err != nil || got != landed || git("for-each-ref", "--format=%(objectname)", "refs/heads/bean") != commit {
		t.Fatalf("replay: %+v, %v", got, err)
	}
	if after, err := os.ReadFile(index); err != nil || !bytes.Equal(before, after) || git("rev-parse", "HEAD") != head {
		t.Fatal("touched index or HEAD")
	}
	if content, err := os.ReadFile(source); err != nil || string(content) != "unstaged\n" {
		t.Fatal("overwrote local changes")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("ran source hooks")
	}
}

func TestWorkflowBranchPreflightAndNoChanges(t *testing.T) {
	root, plan, d, r := workflowBranchFixture(t, "sha1")
	repo, err := workflowBranchRepository(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	deny := func(label string, candidate domain.WorkflowDelivery) {
		t.Helper()
		if save, err := prepareWorkflowBranch(t.Context(), repo, plan, candidate); err == nil || save != nil {
			t.Fatalf("prepared %s", label)
		}
	}
	bad := d
	bad.IssueKey = "docs"
	deny("outside the selected Issue scope", bad)
	bad = d
	bad.PatchSHA = domain.Hash(nil)
	deny("wrong patch SHA", bad)
	bad = d
	bad.PatchText = strings.Replace(d.PatchText, "-original", "-different", 1)
	bad.PatchSHA = domain.Hash([]byte(bad.PatchText))
	deny("incompatible patch", bad)
	plan.Spec.Issues[1].DependsOn = []string{"docs"}
	deny("upstream dependencies", d)
	plan.Spec.Issues[1].DependsOn = nil
	d.PatchText = ""
	d.PatchSHA, d.DeliveryDigest, err = d.Digests()
	if err != nil {
		t.Fatal(err)
	}
	r.DeliveryDigest = d.DeliveryDigest
	plan.Spec.BaseCommit, d.BaseCommit = strings.Repeat("f", 40), strings.Repeat("f", 40)
	deny("missing base even with an empty patch", d)
	plan.Spec.BaseCommit, d.BaseCommit = repo.binding.InitialCommit, repo.binding.InitialCommit
	save, err := prepareWorkflowBranch(t.Context(), repo, plan, d)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := save(r); err != nil || got.Mode != DeliveryNoChanges || got.Branch != "" {
		t.Fatalf("empty delivery: %+v, %v", got, err)
	}
	if got := branchTestGit(t, root, "for-each-ref", "refs/heads/bean"); got != "" {
		t.Fatalf("preflight or empty delivery created a branch: %s", got)
	}
}

func TestWorkflowBranchRefusesChangedRepository(t *testing.T) {
	root, plan, d, r := workflowBranchFixture(t, "sha1")
	repo, err := workflowBranchRepository(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	save, err := prepareWorkflowBranch(t.Context(), repo, plan, d)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo.common, project.BindingFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	branchTestFile(t, path, strings.Replace(string(before), "Fixture", "Rebound", 1))
	if _, err := save(r); !errors.Is(err, domain.Changed) {
		t.Fatalf("changed binding: %v", err)
	}
	branchTestFile(t, path, string(before))
	// A new Git directory might have an identical marker and all base objects.
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(repo.common, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(repo.common, os.DirFS(moved)); err != nil {
		t.Fatal(err)
	}
	if _, err := save(r); !errors.Is(err, domain.Changed) {
		t.Fatalf("replaced Git directory: %v", err)
	}
	if got := branchTestGit(t, root, "for-each-ref", "refs/heads/bean"); got != "" {
		t.Fatalf("wrote into replacement Git directory: %s", got)
	}
}

func TestWorkflowBranchPreservesSymbolicAndUnbornRefs(t *testing.T) {
	root, plan, d, r := workflowBranchFixture(t, "sha1")
	repo, err := workflowBranchRepository(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	save, err := prepareWorkflowBranch(t.Context(), repo, plan, d)
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string { t.Helper(); return branchTestGit(t, root, args...) }
	ref := "refs/heads/bean/workflow/" + domain.Hash([]byte(d.ProjectID+"\x00"+d.DeliveryID+"\x00"+d.DeliveryDigest))
	git("symbolic-ref", ref, "refs/heads/unborn")
	if _, err := save(r); err == nil || git("symbolic-ref", ref) != "refs/heads/unborn" {
		t.Fatal("overwrote a symbolic ref")
	}
	git("symbolic-ref", "--delete", ref)
	linked := filepath.Join(t.TempDir(), "linked")
	git("worktree", "add", "--detach", linked, d.BaseCommit)
	branchTestGit(t, linked, "symbolic-ref", "HEAD", ref)
	if _, err := save(r); err == nil || git("for-each-ref", "refs/heads/bean") != "" {
		t.Fatal("populated an unborn branch in another checkout")
	}
}
