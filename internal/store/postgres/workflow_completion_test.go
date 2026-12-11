package postgres

import (
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func seedWorkflowCompletion(t *testing.T, s *Store, spec domain.WorkflowPlanSpec) (domain.WorkflowExecuteCompletion, domain.DeviceSession) {
	t.Helper()
	ctx := t.Context()
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	run, err := s.DelegateWorkflowRun(ctx, "owner", workflowProject, workflowRunRequest(plan, "z-root", "execute-fixture"))
	if err != nil {
		t.Fatal(err)
	}
	code, err := s.PairCode(ctx, "owner", "completion-worker", 300)
	if err != nil {
		t.Fatal(err)
	}
	device, err := s.Redeem(ctx, code.Code)
	if err != nil {
		t.Fatal(err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running',worker_device=$2,harness='synthetic-linux' WHERE run_id=$1`,
		run.RunID, device.Device+":"+device.Generation)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='running' WHERE issue_id=$1`, run.IssueID)
	return domain.WorkflowExecuteCompletion{
		ProjectID: workflowProject, PlanRevision: plan.Revision, PlanDigest: plan.Digest,
		IssueID: run.IssueID, RunID: run.RunID, Attempt: run.Attempt, CompletionKey: "finish-fixture",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{
			PatchText: "diff --git a/src/code.go b/src/code.go\n--- a/src/code.go\n+++ b/src/code.go\n@@ -1 +1 @@\n-before\n+after\n",
			Summary:   "Update fixture",
			Checks:    []domain.WorkflowCheckResult{{Argv: []string{"go", "test", "./src"}, Exit: 0, Output: "ok"}},
		},
		WorkNote: "Synthetic work note.\n",
	}, device
}

func TestWorkflowExecuteCompletionPersistsOneReceipt(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	completion, device := seedWorkflowCompletion(t, s, spec)
	var validations atomic.Int32
	// This fixture stands in for the Worker's trusted Git patch validator.
	validate := func(base string, scope []string, patch string) error {
		validations.Add(1)
		if base != spec.BaseCommit || !reflect.DeepEqual(scope, []string{"src/code.go"}) || patch != completion.PatchText {
			return domain.Denied
		}
		return nil
	}
	forbidden := completion
	forbidden.PatchText = strings.ReplaceAll(forbidden.PatchText, "src/code.go", "outside.go")
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, forbidden, validate); err != domain.Denied {
		t.Fatalf("outside scope completion: %v", err)
	}
	wrongCheck := completion
	wrongCheck.Checks = []domain.WorkflowCheckResult{{Argv: []string{"go", "test", "./other"}}}
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, wrongCheck, validate); err != domain.BadArtifact {
		t.Fatalf("unapproved check completion: %v", err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET write_paths=ARRAY['outside.go'] WHERE issue_id=$1`, completion.IssueID)
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, forbidden, validate); err != domain.BadArtifact {
		t.Fatalf("materialized write scope differs from approved plan: %v", err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET write_paths=ARRAY['src/code.go'],
		checks_json='[["go","test","./other"]]' WHERE issue_id=$1`, completion.IssueID)
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, wrongCheck, validate); err != domain.BadArtifact {
		t.Fatalf("materialized check argv differs from approved plan: %v", err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET checks_json='[["go","test","./src"]]' WHERE issue_id=$1`, completion.IssueID)
	wrongAttempt := completion
	wrongAttempt.Attempt++
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, wrongAttempt, validate); err != domain.Missing {
		t.Fatalf("wrong attempt completion: %v", err)
	}
	if _, err := s.CompleteWorkflowExecute(ctx, strings.Repeat("a", 64), completion, validate); err != domain.InvalidDeviceTicket {
		t.Fatalf("invalid device completion: %v", err)
	}
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, completion, nil); err != domain.Denied {
		t.Fatalf("missing trusted validator: %v", err)
	}
	otherCode, err := s.PairCode(ctx, "owner", "other-completion-worker", 300)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Redeem(ctx, otherCode.Code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompleteWorkflowExecute(ctx, other.Ticket, completion, validate); err != domain.Denied {
		t.Fatalf("unassigned active device completion: %v", err)
	}
	oversized := completion
	oversized.WorkNote = strings.Repeat("字", domain.MaxProjectMarkdownBytes/3+1)
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, oversized, validate); err != domain.Invalid {
		t.Fatalf("oversized work note completion: %v", err)
	}
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_deliveries`); n != 0 {
		t.Fatalf("refused completion wrote %d deliveries", n)
	}
	var results [4]domain.WorkflowCompletionReceipt
	var errs [4]error
	var group sync.WaitGroup
	for i := range results {
		group.Go(func() { results[i], errs[i] = s.CompleteWorkflowExecute(ctx, device.Ticket, completion, validate) })
	}
	group.Wait()
	for i, result := range results {
		if errs[i] != nil || result != results[0] || result.WorkNoteID == "" || result.DeliveryID == "" ||
			result.IssueID != completion.IssueID || result.RunID != completion.RunID || result.Attempt != completion.Attempt {
			t.Fatalf("concurrent completion %d: %+v (%v)", i, result, errs[i])
		}
	}
	if validations.Load() != 2 {
		t.Fatalf("expected only the rejected patch and the stored patch to be validated, got %d", validations.Load())
	}
	for _, table := range []string{"bean_v2_deliveries", "bean_v2_work_notes"} {
		if count := workflowPlanCount(t, s, "SELECT count(*) FROM "+table); count != 1 {
			t.Fatalf("%s has %d rows", table, count)
		}
	}
	var note string
	if err := s.Pool.QueryRow(ctx, `SELECT body FROM bean_v2_work_notes WHERE note_id=$1`, results[0].WorkNoteID).Scan(&note); err != nil || note != completion.WorkNote {
		t.Fatalf("stored work note: %q (%v)", note, err)
	}
	stored, err := s.WorkflowDelivery(ctx, "owner", workflowProject, results[0].DeliveryID)
	if err != nil || !stored.Current || stored.IssueStatus != "in_review" || stored.PatchText != completion.PatchText ||
		stored.DeliveryDigest != results[0].DeliveryDigest {
		t.Fatalf("stored evidence: %+v (%v)", stored, err)
	}
	changed := completion
	changed.WorkNote += "A second note"
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, changed, validate); err != domain.KeyConflict {
		t.Fatalf("same key altered note: %v", err)
	}
	changed = completion
	changed.CompletionKey = "new-key"
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, changed, validate); err != domain.KeyConflict {
		t.Fatalf("new key for sealed attempt: %v", err)
	}
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	replayed, err := s.CompleteWorkflowExecute(ctx, device.Ticket, completion, validate)
	if err != nil || replayed != results[0] {
		t.Fatalf("superseded exact resend: %+v (%v)", replayed, err)
	}
	if err := s.RevokeDevice(ctx, "owner", device.Device, device.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompleteWorkflowExecute(ctx, device.Ticket, completion, validate); err != domain.InvalidDeviceTicket {
		t.Fatalf("revoked device resend: %v", err)
	}
}

func TestWorkflowExecuteCompletionSeparatesArchivedAndFailedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, beforeRun, beforeIssue, wantRun, wantIssue string
		supersede, fail, requireReview, wantCurrent      bool
	}{
		{name: "unreviewed plan", beforeRun: "running", beforeIssue: "running", wantRun: "completed", wantIssue: "awaiting_accept", wantCurrent: true},
		{name: "late after lost worker", beforeRun: "needs_check", beforeIssue: "needs_check", wantRun: "needs_check", wantIssue: "needs_check", requireReview: true},
		{name: "late after supersession", beforeRun: "running", beforeIssue: "running", wantRun: "running", wantIssue: "running", supersede: true, requireReview: true},
		{name: "failed check", beforeRun: "running", beforeIssue: "running", wantRun: "failed", wantIssue: "needs_check", fail: true, requireReview: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newWorkflowPlanStore(t)
			ctx := t.Context()
			spec := workflowPlanFixture()
			if !tc.requireReview {
				spec.Reviewer = ""
			}
			completion, device := seedWorkflowCompletion(t, s, spec)
			workflowRunExec(t, s, `UPDATE bean_v2_runs SET status=$1 WHERE run_id=$2`, tc.beforeRun, completion.RunID)
			workflowRunExec(t, s, `UPDATE bean_v2_issues SET status=$1 WHERE issue_id=$2`, tc.beforeIssue, completion.IssueID)
			if tc.supersede {
				approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
			}
			if tc.fail {
				completion.Checks[0].Exit = 1
			}
			validate := func(string, []string, string) error { return nil }
			receipt, err := s.CompleteWorkflowExecute(ctx, device.Ticket, completion, validate)
			if err != nil {
				t.Fatal(err)
			}
			replay, err := s.CompleteWorkflowExecute(ctx, device.Ticket, completion, validate)
			if err != nil || replay != receipt {
				t.Fatalf("exact resend: %+v (%v)", replay, err)
			}
			var run, issue string
			var current *string
			if err := s.Pool.QueryRow(ctx, `SELECT r.status,i.status,i.current_delivery_id
				FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id) WHERE r.run_id=$1`, completion.RunID).
				Scan(&run, &issue, &current); err != nil || run != tc.wantRun || issue != tc.wantIssue ||
				(current != nil) != tc.wantCurrent || (current != nil && *current != receipt.DeliveryID) {
				t.Fatalf("states: %s/%s with current %v (%v)", run, issue, current, err)
			}
		})
	}
}
