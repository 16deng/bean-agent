package postgres

import (
	"sync"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func reworkFixtureRequest(t *testing.T, s *Store, withRejectedReview bool) domain.WorkflowReworkRequest {
	t.Helper()
	ctx := t.Context()
	var revision int
	var planDigest, deliveryID, deliveryDigest string
	if withRejectedReview {
		review, _, reviewer := seedReviewCompletion(t, s)
		review.Verdict = "rejected"
		if _, err := s.CompleteWorkflowReview(ctx, reviewer.Ticket, review); err != nil {
			t.Fatal(err)
		}
		revision, planDigest, deliveryID, deliveryDigest = review.PlanRevision, review.PlanDigest, review.DeliveryID, review.DeliveryDigest
	} else {
		spec := workflowPlanFixture()
		spec.Reviewer = ""
		execution, worker := seedWorkflowCompletion(t, s, spec)
		delivery, err := s.CompleteWorkflowExecute(ctx, worker.Ticket, execution, func(string, []string, string) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		revision, planDigest, deliveryID, deliveryDigest = delivery.PlanRevision, delivery.PlanDigest, delivery.DeliveryID, delivery.DeliveryDigest
	}
	return domain.WorkflowReworkRequest{WorkflowRunRequest: domain.WorkflowRunRequest{
		Revision: revision, Digest: planDigest, IssueKey: "z-root", IdempotencyKey: "rework-fixture",
	}, DeliveryID: deliveryID, DeliveryDigest: deliveryDigest}
}

func TestWorkflowReworkTransitions(t *testing.T) {
	for _, tc := range []struct {
		name         string
		rejected     bool
		needsCheck   bool
		wantAttempt  int
		wantConflict domain.Fault
	}{
		{name: "no review required", wantAttempt: 2},
		{name: "review rejected", rejected: true, wantAttempt: 3},
		{name: "needs human check", needsCheck: true, wantConflict: domain.WrongState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newWorkflowPlanStore(t)
			request := reworkFixtureRequest(t, s, tc.rejected)
			if tc.needsCheck {
				workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='needs_check' WHERE current_delivery_id=$1`, request.DeliveryID)
			}
			receipt, err := s.DelegateWorkflowRework(t.Context(), "owner", workflowProject, request)
			if tc.wantConflict != "" {
				if err != tc.wantConflict {
					t.Fatalf("rework should be held for human check: %+v (%v)", receipt, err)
				}
				return
			}
			if err != nil || receipt.Attempt != tc.wantAttempt || receipt.Kind != "execute" {
				t.Fatalf("rework: %+v (%v)", receipt, err)
			}
			var state string
			var current *string
			if err := s.Pool.QueryRow(t.Context(), `SELECT i.status,i.current_delivery_id FROM bean_v2_issues i
				JOIN bean_v2_runs r USING(issue_id) WHERE r.run_id=$1 AND r.status='queued'`, receipt.RunID).
				Scan(&state, &current); err != nil || state != "ready" || current == nil || *current != request.DeliveryID {
				t.Fatalf("ready rework must retain prior evidence pending A2: %s / %v (%v)", state, current, err)
			}
		})
	}
}

func TestWorkflowReworkAndAcceptanceCannotBothWin(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	request := reworkFixtureRequest(t, s, false)
	var reviewErr, acceptErr error
	var group sync.WaitGroup
	group.Go(func() {
		_, reviewErr = s.DelegateWorkflowRework(ctx, "main", workflowProject, request)
	})
	group.Go(func() {
		_, acceptErr = s.AcceptWorkflowDelivery(ctx, "owner", workflowProject, request.DeliveryID, request.DeliveryDigest)
	})
	group.Wait()
	if !((reviewErr == nil && acceptErr == domain.WrongState) || (acceptErr == nil && reviewErr == domain.WrongState)) {
		t.Fatalf("rework and acceptance must serialize: rework %v, acceptance %v", reviewErr, acceptErr)
	}
}
