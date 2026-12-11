package main

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestMuxControlViewReadsOnlyCurrentApprovedProjectPlan(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	repo, base := makeGitRepo(t, "mux-workflow", "", true)
	otherRepo, _ := makeGitRepo(t, "other-workflow", "", true)
	register := func(dir string) domain.Project {
		t.Helper()
		out, stderr, err := runBeanCLI(t, f, dir, f.owner, "init")
		if err != nil {
			t.Fatalf("init: %v (%s)", err, stderr)
		}
		var project domain.Project
		if err := json.Unmarshal([]byte(out), &project); err != nil {
			t.Fatal(err)
		}
		return project
	}
	project := register(repo)
	register(otherRepo)
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	spec := domain.WorkflowPlanSpec{
		Goal: "Read the frozen plan from the control service", BaseCommit: base, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{{IssueKey: "api", Title: "First approved title", Role: "developer", WritePaths: []string{"api.txt"}}},
	}
	draft, err := main.DraftWorkflowPlan(ctx, project.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	view := func(dir, token string, revision int) (string, string, error) {
		return runBeanCLI(t, f, dir, token, "mux", "--plan-revision", strconv.Itoa(revision))
	}
	if out, stderr, err := view(repo, f.main, draft.Revision); err == nil || out != "" || !strings.Contains(stderr, "current approved plan") {
		t.Fatalf("draft view: out=%q, stderr=%q, err=%v", out, stderr, err)
	}
	approved, err := owner.ApproveWorkflowPlan(ctx, project.ID, draft.Revision, draft.Digest)
	if err != nil {
		t.Fatal(err)
	}
	// A linked worktree uses the same Git common-dir binding.
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "--detach", linked, base)
	out, stderr, err := view(linked, f.main, approved.Revision)
	if err != nil || !strings.Contains(out, "Project "+project.ID) || !strings.Contains(out, approved.Digest) ||
		!strings.Contains(out, "Base "+base) || !strings.Contains(out, "api  First approved title") {
		t.Fatalf("approved view: out=%q, stderr=%q, err=%v", out, stderr, err)
	}
	if out, stderr, err := view(otherRepo, f.main, approved.Revision); err == nil || out != "" {
		t.Fatalf("foreign project view: out=%q, stderr=%q, err=%v", out, stderr, err)
	}
	if out, stderr, err := view(repo, "", approved.Revision); err == nil || out != "" || !strings.Contains(stderr, "BEAN_TOKEN") {
		t.Fatalf("missing credential: out=%q, stderr=%q, err=%v", out, stderr, err)
	}
	for _, mismatch := range []struct{ addr, message string }{
		{"127.0.0.1:1", "configured control addresses differ"},
		{"127.0.0.1:invalid", "numeric loopback address and port"},
	} {
		wrong := &fixture{addr: mismatch.addr}
		out, stderr, err := runBeanCLI(t, wrong, repo, f.main, "mux", "--plan-revision", strconv.Itoa(approved.Revision))
		if err == nil || out != "" || !strings.Contains(stderr, mismatch.message) {
			t.Fatalf("mismatched control view: out=%q, stderr=%q, err=%v", out, stderr, err)
		}
	}
	spec.Issues[0].Title = "Replacement title"
	next, err := main.DraftWorkflowPlan(ctx, project.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, project.ID, next.Revision, next.Digest); err != nil {
		t.Fatal(err)
	}
	if out, stderr, err := view(repo, f.main, approved.Revision); err == nil || out != "" || !strings.Contains(stderr, "superseded") {
		t.Fatalf("superseded view: out=%q, stderr=%q, err=%v", out, stderr, err)
	}
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var runs, deliveries int
	if err := conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM bean_v2_runs), (SELECT count(*) FROM bean_v2_deliveries)`).Scan(&runs, &deliveries); err != nil || runs != 0 || deliveries != 0 {
		t.Fatalf("control view wrote workflow state: runs=%d, deliveries=%d, err=%v", runs, deliveries, err)
	}
}
