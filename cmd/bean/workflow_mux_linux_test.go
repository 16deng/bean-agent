package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func registerMuxFixtureProject(t *testing.T, f *fixture, dir string) domain.Project {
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

func TestMuxControlViewReadsOnlyCurrentApprovedProjectPlan(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	repo, base := makeGitRepo(t, "mux-workflow", "", true)
	otherRepo, _ := makeGitRepo(t, "other-workflow", "", true)
	project := registerMuxFixtureProject(t, f, repo)
	registerMuxFixtureProject(t, f, otherRepo)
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

func TestMuxControlViewReadsExactDeliveryAndArchivedEvidence(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	repo, base := makeGitRepo(t, "mux-delivery", "", true)
	otherRepo, otherBase := makeGitRepo(t, "other-delivery", "", true)
	project := registerMuxFixtureProject(t, f, repo)
	otherProject := registerMuxFixtureProject(t, f, otherRepo)
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	approvePlan := func(id, base string) domain.WorkflowPlan {
		t.Helper()
		spec := domain.WorkflowPlanSpec{
			Goal: "View delivery evidence", BaseCommit: base, Acceptor: "owner",
			Issues: []domain.WorkflowIssueSpec{{IssueKey: "doc", Title: "Update notes", Role: "developer", WritePaths: []string{"README.md"}}},
		}
		draft, err := main.DraftWorkflowPlan(ctx, id, spec)
		if err != nil {
			t.Fatal(err)
		}
		approved, err := owner.ApproveWorkflowPlan(ctx, id, draft.Revision, draft.Digest)
		if err != nil {
			t.Fatal(err)
		}
		return approved
	}
	plan := approvePlan(project.ID, base)
	otherPlan := approvePlan(otherProject.ID, otherBase)

	// Seed two archived versions here. TestMuxWorkflowAcceptDevicePTY uses the Device HTTP path.
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var issueID string
	if err := conn.QueryRow(ctx, `SELECT issue_id FROM bean_v2_issues WHERE project_id=$1 AND plan_revision=$2 AND issue_key='doc'`, project.ID, plan.Revision).Scan(&issueID); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(id, run string, attempt int, patch string) (string, string) {
		t.Helper()
		evidence := domain.WorkflowDeliveryEvidence{
			PatchText: patch, Summary: "Update notes",
			Checks: []domain.WorkflowCheckResult{{Argv: []string{"go", "test", "./..."}, Exit: 0, Output: "ok\r\n"}},
		}
		patchSHA, digest, err := evidence.Digests()
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO bean_v2_runs (run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,status)
			VALUES ($1,$2,$3,'execute',$1,$4,'completed')`, run, issueID, attempt, plan.Digest)
		exec(`INSERT INTO bean_v2_deliveries (delivery_id,run_id,issue_id,attempt,completion_key,payload_sha256,
			patch_text,patch_sha256,checks_json,summary,delivery_digest) VALUES ($1,$2,$3,$4,$1,$5,$6,$7,$8,$9,$5)`,
			id, run, issueID, attempt, digest, patch, patchSHA, evidence.Checks, evidence.Summary)
		return patchSHA, digest
	}
	const patchA = "--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-# mux-delivery\n+  Version A  \n"
	patchSHA, digest := seed("delivery-a", "run-a", 1, patchA)
	exec(`UPDATE bean_v2_issues SET current_delivery_id='delivery-a',status='awaiting_accept' WHERE issue_id=$1`, issueID)
	view := func(dir string, revision int, id string) (string, string, error) {
		return runBeanCLI(t, f, dir, f.main, "mux", "--plan-revision", strconv.Itoa(revision), "--delivery-id", id)
	}
	out, stderr, err := view(repo, plan.Revision, "delivery-a")
	if err != nil || !strings.Contains(out, "Delivery delivery-a · current") || !strings.Contains(out, "Run run-a · attempt 1") ||
		!strings.Contains(out, "Patch SHA-256 "+patchSHA) || !strings.Contains(out, "Delivery SHA-256 "+digest) ||
		!strings.Contains(out, patchA) || !strings.Contains(out, "ok\\u{000D}\n") || strings.ContainsRune(out, '\r') {
		t.Fatalf("current delivery view: out=%q, stderr=%q, err=%v", out, stderr, err)
	}
	seed("delivery-b", "run-b", 2, strings.ReplaceAll(patchA, "Version A", "Version B"))
	exec(`UPDATE bean_v2_issues SET current_delivery_id='delivery-b',status='in_review' WHERE issue_id=$1`, issueID)
	if out, stderr, err := view(repo, plan.Revision, "delivery-a"); err != nil || !strings.Contains(out, "Delivery delivery-a · archived") ||
		!strings.Contains(out, digest) || strings.Contains(out, "Version B") {
		t.Fatalf("archived delivery view: out=%q, stderr=%q, err=%v", out, stderr, err)
	}
	if out, stderr, err := view(repo, plan.Revision, "delivery-b"); err != nil || !strings.Contains(out, "Delivery delivery-b · current") ||
		!strings.Contains(out, "Version B") || strings.Contains(out, "Version A") {
		t.Fatalf("replacement delivery view: out=%q, stderr=%q, err=%v", out, stderr, err)
	}
	if out, stderr, err := view(otherRepo, otherPlan.Revision, "delivery-a"); err == nil || out != "" {
		t.Fatalf("cross-project delivery view: out=%q, stderr=%q, err=%v", out, stderr, err)
	}
	newPlan := approvePlan(project.ID, base)
	if out, stderr, err := view(repo, newPlan.Revision, "delivery-a"); err == nil || out != "" || !strings.Contains(stderr, "does not match the selected plan") {
		t.Fatalf("wrong plan delivery view: out=%q, stderr=%q, err=%v", out, stderr, err)
	}
	if out, stderr, err := view(repo, plan.Revision, "delivery-b"); err != nil || !strings.Contains(out, "Delivery delivery-b · archived") {
		t.Fatalf("superseded delivery view: out=%q, stderr=%q, err=%v", out, stderr, err)
	}
	if got, err := os.ReadFile(filepath.Join(repo, "README.md")); err != nil || string(got) != "# mux-delivery\n" {
		t.Fatalf("reading a delivery changed the working tree: %q (%v)", got, err)
	}
	var accepted int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM bean_v2_deliveries WHERE accepted_at IS NOT NULL`).Scan(&accepted); err != nil || accepted != 0 {
		t.Fatalf("read-only view recorded %d acceptances (%v)", accepted, err)
	}
}
