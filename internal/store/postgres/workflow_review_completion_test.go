package postgres

import (
	"strings"
	"sync"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func seedReviewCompletion(t *testing.T, s *Store) (domain.WorkflowReviewCompletion, domain.DeviceSession, domain.DeviceSession) {
	t.Helper()
	ctx := t.Context()
	execution, executor := seedWorkflowCompletion(t, s, workflowPlanFixture())
	delivery, err := s.CompleteWorkflowExecute(ctx, executor.Ticket, execution, func(string, []string, string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	review, err := s.DelegateWorkflowReview(ctx, "owner", workflowProject, domain.WorkflowReviewRequest{
		WorkflowRunRequest: domain.WorkflowRunRequest{
			Revision: execution.PlanRevision, Digest: execution.PlanDigest, IssueKey: "z-root", IdempotencyKey: "review-fixture",
		},
		DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	code, err := s.PairCode(ctx, "owner", "independent-review-fixture", 300)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := s.Redeem(ctx, code.Code)
	if err != nil {
		t.Fatal(err)
	}
	// Worker admission and start are fixture state. The review and sign-off
	// transactions are exercised against their real PostgreSQL rows.
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running',worker_device=$2,harness='synthetic-review' WHERE run_id=$1`,
		review.RunID, reviewer.Device+":"+reviewer.Generation)
	return domain.WorkflowReviewCompletion{
		ProjectID: workflowProject, PlanRevision: execution.PlanRevision, PlanDigest: execution.PlanDigest,
		IssueID: review.IssueID, RunID: review.RunID, Attempt: review.Attempt, CompletionKey: "fixture-verdict",
		DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest, Verdict: "approved", Reason: "Reviewed the exact patch.",
	}, executor, reviewer
}

func TestWorkflowReviewCompletionPersistsOneDecision(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	request, executor, reviewer := seedReviewCompletion(t, s)
	expect := func(ticket string, r domain.WorkflowReviewCompletion, want domain.Fault) {
		t.Helper()
		if receipt, err := s.CompleteWorkflowReview(ctx, ticket, r); err != want || receipt != (domain.WorkflowReviewCompletionReceipt{}) {
			t.Fatalf("review completion receipt %+v, error %v, want %v", receipt, err, want)
		}
	}
	expect(executor.Ticket, request, domain.Denied)
	expect(strings.Repeat("d", 64), request, domain.InvalidDeviceTicket)
	wrongAttempt := request
	wrongAttempt.Attempt++
	expect(reviewer.Ticket, wrongAttempt, domain.Missing)
	wrongDelivery := request
	wrongDelivery.DeliveryDigest = strings.Repeat("c", 64)
	expect(reviewer.Ticket, wrongDelivery, domain.Stale)
	tooLong := request
	tooLong.Reason = strings.Repeat("字", domain.MaxProjectMarkdownBytes/3+1)
	expect(reviewer.Ticket, tooLong, domain.Invalid)
	changed := request
	changed.ProjectID = otherWorkflowProject
	expect(reviewer.Ticket, changed, domain.Missing)

	workflowRunExec(t, s, `UPDATE bean_v2_runs SET worker_device=$2 WHERE run_id=$1`,
		request.RunID, executor.Device+":"+executor.Generation)
	expect(executor.Ticket, request, domain.Denied)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET worker_device=$2 WHERE run_id=$1`,
		request.RunID, reviewer.Device+":"+reviewer.Generation)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_review_receipts`); count != 0 {
		t.Fatalf("rejected review wrote %d rows", count)
	}

	var receipts [4]domain.WorkflowReviewCompletionReceipt
	var failures [4]error
	var group sync.WaitGroup
	for i := range receipts {
		group.Go(func() { receipts[i], failures[i] = s.CompleteWorkflowReview(ctx, reviewer.Ticket, request) })
	}
	group.Wait()
	for i, receipt := range receipts {
		if failures[i] != nil || receipt != receipts[0] || receipt.Archived || receipt.RecordedAt.IsZero() ||
			receipt.DeliveryID != request.DeliveryID || receipt.DeliveryDigest != request.DeliveryDigest || receipt.Verdict != request.Verdict {
			t.Fatalf("review completion %d: %+v (%v)", i, receipt, failures[i])
		}
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_review_receipts`); count != 1 {
		t.Fatalf("concurrent reviewer wrote %d receipts", count)
	}
	changed = request
	changed.Reason = "A different reason"
	expect(reviewer.Ticket, changed, domain.KeyConflict)
	changed = request
	changed.CompletionKey = "changed-key"
	expect(reviewer.Ticket, changed, domain.KeyConflict)
	accepted, err := s.AcceptWorkflowDelivery(ctx, "owner", workflowProject, request.DeliveryID, request.DeliveryDigest)
	if err != nil || accepted.DeliveryID != request.DeliveryID || accepted.AcceptedBy != "owner" {
		t.Fatalf("independent review did not permit exact sign-off: %+v (%v)", accepted, err)
	}
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	replay, err := s.CompleteWorkflowReview(ctx, reviewer.Ticket, request)
	if err != nil || replay != receipts[0] {
		t.Fatalf("review replay after supersession: %+v (%v)", replay, err)
	}
	if err := s.RevokeDevice(ctx, "owner", reviewer.Device, reviewer.Generation); err != nil {
		t.Fatal(err)
	}
	expect(reviewer.Ticket, request, domain.InvalidDeviceTicket)
}

func TestWorkflowReviewCompletionPreservesRejectedAndArchivedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, runBefore, issueBefore, runAfter, issueAfter string
		superseded, archived                                        bool
	}{
		{name: "current rejection", verdict: "rejected", runBefore: "running", issueBefore: "in_review", runAfter: "completed", issueAfter: "rework"},
		{name: "lost review", verdict: "approved", runBefore: "needs_check", issueBefore: "needs_check", runAfter: "needs_check", issueAfter: "needs_check", archived: true},
		{name: "superseded review", verdict: "approved", runBefore: "running", issueBefore: "in_review", runAfter: "running", issueAfter: "in_review", superseded: true, archived: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newWorkflowPlanStore(t)
			ctx := t.Context()
			request, _, reviewer := seedReviewCompletion(t, s)
			request.Verdict = tc.verdict
			workflowRunExec(t, s, `UPDATE bean_v2_runs SET status=$2 WHERE run_id=$1`, request.RunID, tc.runBefore)
			workflowRunExec(t, s, `UPDATE bean_v2_issues SET status=$2 WHERE issue_id=$1`, request.IssueID, tc.issueBefore)
			if tc.superseded {
				approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
			}
			receipt, err := s.CompleteWorkflowReview(ctx, reviewer.Ticket, request)
			if err != nil || receipt.Archived != tc.archived || receipt.Verdict != tc.verdict {
				t.Fatalf("review decision: %+v (%v)", receipt, err)
			}
			replayed, err := s.CompleteWorkflowReview(ctx, reviewer.Ticket, request)
			if err != nil || replayed != receipt {
				t.Fatalf("review receipt replay: %+v (%v)", replayed, err)
			}
			var run, issue, current, reason string
			var recordedRun, verdict *string
			if err := s.Pool.QueryRow(ctx, `SELECT r.status,i.status,i.current_delivery_id,d.review_run_id,d.review_verdict,x.reason
				FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
				JOIN bean_v2_deliveries d ON d.delivery_id=r.target_delivery_id
				JOIN bean_v2_review_receipts x ON x.run_id=r.run_id WHERE r.run_id=$1`, request.RunID).
				Scan(&run, &issue, &current, &recordedRun, &verdict, &reason); err != nil || run != tc.runAfter || issue != tc.issueAfter ||
				current != request.DeliveryID || reason != request.Reason {
				t.Fatalf("wrong final review state: %s/%s for %s, reason %q (%v)", run, issue, current, reason, err)
			}
			if tc.archived {
				if recordedRun != nil || verdict != nil {
					t.Fatal("archived review changed the candidate decision")
				}
			} else if recordedRun == nil || *recordedRun != request.RunID || verdict == nil || *verdict != tc.verdict {
				t.Fatal("current rejection did not retain the exact decision")
			}
			if _, err := s.AcceptWorkflowDelivery(ctx, "owner", workflowProject, request.DeliveryID, request.DeliveryDigest); err == nil {
				t.Fatal("archived or rejected review permitted sign-off")
			}
		})
	}
}
