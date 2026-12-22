//go:build linux || darwin

package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func editsGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func workflowEditsFixture(t *testing.T) (repo, base string, manifest domain.WorkflowExecuteManifest) {
	t.Helper()
	repo = t.TempDir()
	editsGit(t, repo, "init", "-q")
	editsGit(t, repo, "config", "user.name", "Test")
	editsGit(t, repo, "config", "user.email", "test@example.invalid")
	if err := writeTestFile(repo, "a.txt", "one\n"); err != nil {
		t.Fatal(err)
	}
	editsGit(t, repo, "add", ".")
	editsGit(t, repo, "commit", "-qm", "init")
	base = editsGit(t, repo, "rev-parse", "HEAD")
	manifest = domain.WorkflowExecuteManifest{
		WorkflowStartReceipt: domain.WorkflowStartReceipt{
			ProjectID: "fixture-project", PlanRevision: 2, PlanDigest: strings.Repeat("a", 64),
			IssueID: "issue_" + strings.Repeat("b", 64), RunID: "run_" + strings.Repeat("c", 64),
			Attempt: 1, Harness: "codex", BaseCommit: base, Status: "running",
		},
		IssueKey: "issue", Title: "Edit via PTY", Role: "developer",
		WritePaths: []string{"a.txt"}, ChecksResolved: domain.WorkflowChecks{},
		UpstreamDeliveries: []domain.WorkflowUpstreamDelivery{},
	}
	return repo, base, manifest
}

func TestRunWorkflowEditsCapturesAllowedChangesAndChecks(t *testing.T) {
	repo, _, manifest := workflowEditsFixture(t)
	got, err := RunWorkflowEdits(context.Background(), repo, manifest, nil, func(_ context.Context, checkout string) error {
		return writeTestFile(checkout, "a.txt", "two\n")
	})
	if err != nil {
		t.Fatalf("RunWorkflowEdits: %v", err)
	}
	if !strings.Contains(got.PatchText, "-one") || !strings.Contains(got.PatchText, "+two") {
		t.Fatalf("unexpected patch:/n%s", got.PatchText)
	}
	if got.Summary != "Edit via PTY" || got.Checks == nil || len(got.Checks) != 0 {
		t.Fatalf("unexpected evidence: %+v", got)
	}
	if _, _, err := got.Digests(); err != nil {
		t.Fatalf("evidence digests: %v", err)
	}
	// The business repository working tree stays untouched.
	if data := readTestFile(t, repo, "a.txt"); data != "one\n" {
		t.Fatalf("business repo modified: %q", data)
	}
}

func TestRunWorkflowEditsRejectsOutOfScopePath(t *testing.T) {
	repo, _, manifest := workflowEditsFixture(t)
	_, err := RunWorkflowEdits(context.Background(), repo, manifest, nil, func(_ context.Context, checkout string) error {
		if err := writeTestFile(checkout, "a.txt", "two\n"); err != nil {
			return err
		}
		return writeTestFile(checkout, "outside.txt", "escape\n")
	})
	if !errors.Is(err, domain.Denied) {
		t.Fatalf("out-of-scope edit error = %v, want Denied", err)
	}
}

func TestRunWorkflowEditsAllowsNewFileInApprovedDirectory(t *testing.T) {
	repo, _, manifest := workflowEditsFixture(t)
	manifest.WritePaths = []string{"a.txt", "dir"}
	got, err := RunWorkflowEdits(context.Background(), repo, manifest, nil, func(_ context.Context, checkout string) error {
		if err := writeTestFile(checkout, "a.txt", "two\n"); err != nil {
			return err
		}
		if err := mkdirAllTest(checkout, "dir"); err != nil {
			return err
		}
		return writeTestFile(checkout, "dir/new.txt", "created\n")
	})
	if err != nil {
		t.Fatalf("RunWorkflowEdits new file: %v", err)
	}
	if !strings.Contains(got.PatchText, "dir/new.txt") || !strings.Contains(got.PatchText, "+created") {
		t.Fatalf("new file missing from patch:/n%s", got.PatchText)
	}
}

func writeTestFile(dir, rel, content string) error {
	return os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(content), 0600)
}

func readTestFile(t *testing.T, dir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func mkdirAllTest(dir, rel string) error {
	return os.MkdirAll(filepath.Join(dir, filepath.FromSlash(rel)), 0700)
}
