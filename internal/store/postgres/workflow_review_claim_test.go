package postgres

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

type workflowReviewClaimFixture struct {
	plan      domain.WorkflowPlan
	execution domain.WorkflowRunReceipt
	executor  domain.DeviceSession
	review    domain.WorkflowReviewReceipt
	request   domain.WorkflowReviewClaimRequest
}

func seedWorkflowReviewClaim(t *testing.T, s *Store) workflowReviewClaimFixture {
	t.Helper()
	ctx := t.Context()
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	seedWorkflowRunDelivery(t, s, plan, "z-root", "upstream-for-review", 1, true)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='ready' WHERE project_id=$1 AND plan_revision=$2 AND issue_key='b-dependent'`,
		plan.ProjectID, plan.Revision)
	execution, claim := queueWorkflowClaim(t, s, plan, "b-dependent")
	executor := pairWorkflowClaimDevice(t, s, "review-target-executor")
	if _, err := s.ClaimWorkflowRun(ctx, executor.Ticket, plan.ProjectID, claim, func(scope domain.WorkflowClaimScope) bool {
		return scope.Kind == "execute" && scope.Role == "developer"
	}); err != nil {
		t.Fatal(err)
	}
	// The Store-only review claim fixture leaves the separate start operation to its own tests.
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running' WHERE run_id=$1`, execution.RunID)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='running' WHERE issue_id=$1`, execution.IssueID)
	delivery, err := s.CompleteWorkflowExecute(ctx, executor.Ticket, domain.WorkflowExecuteCompletion{
		ProjectID: plan.ProjectID, PlanRevision: plan.Revision, PlanDigest: plan.Digest, IssueID: execution.IssueID,
		RunID: execution.RunID, Attempt: execution.Attempt, CompletionKey: "review-target-completion",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{
			PatchText: "fixture patch", Summary: "Update sample", Checks: []domain.WorkflowCheckResult{},
		},
	}, func(_ string, paths []string, _ string) error {
		return domain.CheckWorkflowWritePaths(paths, []string{"src/sample.go"})
	})
	if err != nil {
		t.Fatal(err)
	}
	review, err := s.DelegateWorkflowReview(ctx, "owner", plan.ProjectID, domain.WorkflowReviewRequest{
		WorkflowRunRequest: workflowRunRequest(plan, execution.IssueKey, "review-claim-dispatch"),
		DeliveryID:         delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	return workflowReviewClaimFixture{plan: plan, execution: execution, executor: executor, review: review,
		request: domain.WorkflowReviewClaimRequest{
			RunID: review.RunID, Attempt: review.Attempt, Revision: review.PlanRevision, Digest: review.PlanDigest,
			Harness: "review-fixture", DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
		},
	}
}

func requireWorkflowReviewClaimFault(t *testing.T, s *Store, ticket, project string, request domain.WorkflowReviewClaimRequest, admit func(domain.WorkflowClaimScope) bool, want error) {
	t.Helper()
	got, err := s.ClaimWorkflowReview(t.Context(), ticket, project, request, admit)
	if err != want || !reflect.DeepEqual(got, domain.WorkflowReviewClaimReceipt{}) {
		t.Fatalf("review claim returned %+v and %v, want an empty receipt and %v", got, err, want)
	}
}

func TestWorkflowReviewClaimBindsIndependentDeviceAndExactInputs(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	fixture := seedWorkflowReviewClaim(t, s)
	request, project := fixture.request, fixture.plan.ProjectID
	reviewer := pairWorkflowClaimDevice(t, s, "independent-reviewer")
	other := pairWorkflowClaimDevice(t, s, "different-reviewer")
	scope := domain.WorkflowClaimScope{ProjectID: project, Device: reviewer.Device, Generation: reviewer.Generation,
		Harness: request.Harness, Role: fixture.plan.Spec.Reviewer, Kind: "review"}
	admit := func(actual domain.WorkflowClaimScope) bool { return actual == scope }
	allow := func(domain.WorkflowClaimScope) bool { return true }
	reject := func(ticket string, request domain.WorkflowReviewClaimRequest, policy func(domain.WorkflowClaimScope) bool, want error) {
		t.Helper()
		requireWorkflowReviewClaimFault(t, s, ticket, project, request, policy, want)
	}

	reject(reviewer.Ticket, request, nil, domain.Denied)
	reject("owner", request, allow, domain.InvalidDeviceTicket)
	reject(reviewer.Generation, request, allow, domain.InvalidDeviceTicket)
	reject(other.Ticket, request, admit, domain.Denied)
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, otherWorkflowProject, workflowPlanFixture()))
	requireWorkflowReviewClaimFault(t, s, reviewer.Ticket, otherWorkflowProject, request, allow, domain.Missing)
	wrongRole := scope
	wrongRole.Role = "developer"
	reject(reviewer.Ticket, request, func(actual domain.WorkflowClaimScope) bool { return actual == wrongRole }, domain.Denied)
	reject(fixture.executor.Ticket, request, allow, domain.Denied)
	if err := s.RevokeDevice(ctx, "owner", fixture.executor.Device, fixture.executor.Generation); err != nil {
		t.Fatal(err)
	}
	replacement := pairWorkflowClaimDevice(t, s, fixture.executor.Device)
	reject(fixture.executor.Ticket, request, allow, domain.InvalidDeviceTicket)
	reject(replacement.Ticket, request, allow, domain.Denied)

	for _, invalid := range []struct {
		change func(*domain.WorkflowReviewClaimRequest)
		fault  error
	}{
		{func(r *domain.WorkflowReviewClaimRequest) { r.Digest = strings.Repeat("b", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewClaimRequest) { r.DeliveryDigest = strings.Repeat("c", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewClaimRequest) { r.DeliveryID = "old-delivery" }, domain.Stale},
		{func(r *domain.WorkflowReviewClaimRequest) { r.Attempt++ }, domain.Missing},
		{func(r *domain.WorkflowReviewClaimRequest) { r.RunID = fixture.execution.RunID }, domain.Missing},
		{func(r *domain.WorkflowReviewClaimRequest) { r.Harness = "../review" }, domain.Invalid},
	} {
		changed := request
		invalid.change(&changed)
		reject(reviewer.Ticket, changed, allow, invalid.fault)
	}
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs WHERE run_id=$1 AND status='queued'
		AND worker_device IS NULL AND harness IS NULL`, request.RunID); n != 1 {
		t.Fatal("a refused review claim changed its assignment")
	}

	workflowRunExec(t, s, `UPDATE bean_v2_issues SET role='writer' WHERE issue_id=$1`, fixture.review.IssueID)
	reject(reviewer.Ticket, request, admit, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET role='developer' WHERE issue_id=$1`, fixture.review.IssueID)

	// Even another signed delivery for the same upstream issue cannot replace the execution's pin.
	laterPin := seedWorkflowRunDelivery(t, s, fixture.plan, "z-root", "another-signed-upstream", 2, true)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json=$2 WHERE run_id=$1`,
		request.RunID, []domain.WorkflowUpstreamDelivery{laterPin})
	reject(reviewer.Ticket, request, admit, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json=$2 WHERE run_id=$1`, request.RunID, fixture.execution.UpstreamDeliveries)
	originalPin := fixture.execution.UpstreamDeliveries[0]
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_at=NULL,accepted_by=NULL WHERE delivery_id=$1`, originalPin.DeliveryID)
	reject(reviewer.Ticket, request, admit, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_at=statement_timestamp(),accepted_by='owner' WHERE delivery_id=$1`, originalPin.DeliveryID)

	got, err := s.ClaimWorkflowReview(ctx, reviewer.Ticket, project, request, admit)
	want := domain.WorkflowReviewClaimReceipt{
		WorkflowClaimReceipt: domain.WorkflowClaimReceipt{
			ProjectID: project, PlanRevision: request.Revision, PlanDigest: request.Digest,
			RunID: request.RunID, Attempt: request.Attempt, IssueID: fixture.review.IssueID, IssueKey: fixture.review.IssueKey,
			Kind: "review", Status: "claimed", Device: reviewer.Device, Generation: reviewer.Generation,
			Harness: request.Harness, BaseCommit: fixture.plan.Spec.BaseCommit, WritePaths: []string{},
			UpstreamDeliveries: fixture.execution.UpstreamDeliveries,
		},
		TargetDeliveryID: request.DeliveryID, TargetDeliveryDigest: request.DeliveryDigest,
		TargetRunID: fixture.execution.RunID, TargetAttempt: fixture.execution.Attempt,
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("review claim %+v (%v), want %+v", got, err, want)
	}
	encoded, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(encoded), `"write_paths":[]`) || strings.Contains(string(encoded), reviewer.Ticket) {
		t.Fatal("review receipt must have an explicit empty write scope and omit credentials")
	}
	if replay, err := s.ClaimWorkflowReview(ctx, reviewer.Ticket, project, request, admit); err != nil || !reflect.DeepEqual(got, replay) {
		t.Fatalf("exact review claim replay %+v (%v)", replay, err)
	}
	reject(other.Ticket, request, allow, domain.WrongState)
	otherHarness := request
	otherHarness.Harness = "other-review-harness"
	reject(reviewer.Ticket, otherHarness, allow, domain.WrongState)
	reject(reviewer.Ticket, request, nil, domain.Denied)
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs r JOIN bean_v2_issues i USING (issue_id)
		WHERE r.run_id=$1 AND r.status='claimed' AND r.worker_device=$2 AND r.harness=$3 AND r.last_heartbeat_at IS NULL
		AND i.status='in_review' AND i.current_delivery_id=$4`, request.RunID, reviewer.Device+":"+reviewer.Generation,
		request.Harness, request.DeliveryID); n != 1 {
		t.Fatal("claim changed the review issue, target, or heartbeat")
	}
	if err := s.RevokeDevice(ctx, "owner", reviewer.Device, reviewer.Generation); err != nil {
		t.Fatal(err)
	}
	reject(reviewer.Ticket, request, allow, domain.InvalidDeviceTicket)
	replacementReviewer := pairWorkflowClaimDevice(t, s, reviewer.Device)
	reject(replacementReviewer.Ticket, request, allow, domain.WrongState)

	newPlan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, project, workflowPlanFixture()))
	if newPlan.Revision <= fixture.plan.Revision {
		t.Fatal("fixture did not supersede the claimed review plan")
	}
	reject(other.Ticket, request, allow, domain.Stale)
}

func TestWorkflowReviewClaimRejectsStaleTargetAndExistingDecision(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	fixture := seedWorkflowReviewClaim(t, s)
	request, project := fixture.request, fixture.plan.ProjectID
	reviewer := pairWorkflowClaimDevice(t, s, "candidate-reviewer")
	admit := func(scope domain.WorkflowClaimScope) bool {
		return scope.Role == fixture.plan.Spec.Reviewer && scope.Kind == "review"
	}
	refuse := func(want error) {
		t.Helper()
		requireWorkflowReviewClaimFault(t, s, reviewer.Ticket, project, request, admit, want)
	}
	for _, state := range []string{"running", "needs_check", "completed"} {
		workflowRunExec(t, s, `UPDATE bean_v2_runs SET status=$2 WHERE run_id=$1`, request.RunID, state)
		refuse(domain.WrongState)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='queued' WHERE run_id=$1`, request.RunID)
	newer := seedWorkflowRunDelivery(t, s, fixture.plan, fixture.review.IssueKey, "new-candidate", request.Attempt+1, false)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='in_review' WHERE issue_id=$1`, fixture.review.IssueID)
	refuse(domain.Stale)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=$2 WHERE issue_id=$1`, fixture.review.IssueID, request.DeliveryID)
	refuse(domain.WrongState)
	workflowRunExec(t, s, `DELETE FROM bean_v2_deliveries WHERE delivery_id=$1`, newer.DeliveryID)
	workflowRunExec(t, s, `DELETE FROM bean_v2_runs WHERE issue_id=$1 AND attempt=$2`, fixture.review.IssueID, request.Attempt+1)
	if _, err := s.ClaimWorkflowReview(ctx, reviewer.Ticket, project, request, admit); err != nil {
		t.Fatal(err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running' WHERE run_id=$1`, request.RunID)
	decision, err := s.CompleteWorkflowReview(ctx, reviewer.Ticket, domain.WorkflowReviewCompletion{
		ProjectID: project, PlanRevision: request.Revision, PlanDigest: request.Digest,
		RunID: request.RunID, Attempt: request.Attempt, IssueID: fixture.review.IssueID,
		DeliveryID: request.DeliveryID, DeliveryDigest: request.DeliveryDigest,
		CompletionKey: "review-claim-verdict", Verdict: "approved", Reason: "Reviewed the assigned delivery.",
	})
	if err != nil || decision.Archived || decision.DeliveryDigest != request.DeliveryDigest {
		t.Fatalf("assigned review could not complete the exact delivery: %+v (%v)", decision, err)
	}
	refuse(domain.WrongState)
	// A queued state cannot supersede evidence that this delivery was already reviewed.
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='in_review' WHERE issue_id=$1`, fixture.review.IssueID)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='queued',worker_device=NULL,harness=NULL WHERE run_id=$1`, request.RunID)
	refuse(domain.WrongState)
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_review_receipts WHERE run_id=$1 AND NOT archived`, request.RunID); n != 1 {
		t.Fatal("review claim changed the completed decision")
	}
}

func TestWorkflowReviewClaimConcurrentDevices(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	fixture := seedWorkflowReviewClaim(t, s)
	request, project := fixture.request, fixture.plan.ProjectID
	devices := []domain.DeviceSession{
		pairWorkflowClaimDevice(t, s, "review-worker-a"), pairWorkflowClaimDevice(t, s, "review-worker-b"),
		pairWorkflowClaimDevice(t, s, "review-worker-c"), pairWorkflowClaimDevice(t, s, "review-worker-d"),
	}
	admit := func(scope domain.WorkflowClaimScope) bool {
		return scope.Role == fixture.plan.Spec.Reviewer && scope.Kind == "review"
	}
	receipts := make([]domain.WorkflowReviewClaimReceipt, len(devices))
	failures := make([]error, len(devices))
	var group sync.WaitGroup
	begin := make(chan struct{})
	for i, device := range devices {
		group.Go(func() {
			<-begin
			receipts[i], failures[i] = s.ClaimWorkflowReview(ctx, device.Ticket, project, request, admit)
		})
	}
	close(begin)
	group.Wait()
	winners := 0
	for i, err := range failures {
		switch err {
		case nil:
			winners++
			winner := devices[i]
			receipt := receipts[i]
			if receipt.Device != winner.Device || receipt.Generation != winner.Generation || receipt.TargetRunID != fixture.execution.RunID {
				t.Fatalf("wrong review assignment: %+v", receipt)
			}
			if replay, err := s.ClaimWorkflowReview(ctx, winner.Ticket, project, request, admit); err != nil || !reflect.DeepEqual(replay, receipt) {
				t.Fatalf("winner replay %+v (%v), want %+v", replay, err, receipt)
			}
		case domain.WrongState:
			if !reflect.DeepEqual(receipts[i], domain.WorkflowReviewClaimReceipt{}) {
				t.Fatalf("losing Device got a review receipt: %+v", receipts[i])
			}
		default:
			t.Fatalf("unexpected competing claim failure: %v", err)
		}
	}
	if winners != 1 {
		t.Fatalf("review claim produced %d winners", winners)
	}
}
