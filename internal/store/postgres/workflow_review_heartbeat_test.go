package postgres

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowReviewHeartbeatRefreshesOnlyAssignedRunningReview(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	fixture := seedWorkflowReviewClaim(t, s)
	project := fixture.plan.ProjectID
	request := domain.WorkflowReviewStartRequest{Claim: fixture.request, BaseCommit: fixture.plan.Spec.BaseCommit}
	reviewer := pairWorkflowClaimDevice(t, s, "heartbeat-reviewer")
	other := pairWorkflowClaimDevice(t, s, "heartbeat-unassigned")
	admit := func(scope domain.WorkflowClaimScope) bool {
		return scope.Kind == "review" && scope.Role == fixture.plan.Spec.Reviewer
	}
	refuse := func(ticket string, r domain.WorkflowReviewStartRequest, policy func(domain.WorkflowClaimScope) bool, want error) {
		t.Helper()
		got, err := s.HeartbeatWorkflowReview(ctx, ticket, project, r, policy)
		if err != want || !reflect.DeepEqual(got, domain.WorkflowReviewHeartbeatReceipt{}) {
			t.Fatalf("review heartbeat returned %+v and %v, want an empty receipt and %v", got, err, want)
		}
	}
	refuse(reviewer.Ticket, request, admit, domain.Denied)
	claim, err := s.ClaimWorkflowReview(ctx, reviewer.Ticket, project, request.Claim, admit)
	if err != nil {
		t.Fatal(err)
	}
	refuse(reviewer.Ticket, request, admit, domain.WrongState)
	var heartbeat *time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT last_heartbeat_at FROM bean_v2_runs WHERE run_id=$1`, claim.RunID).
		Scan(&heartbeat); err != nil || heartbeat != nil {
		t.Fatalf("an unstarted review acquired a heartbeat: %v (%v)", heartbeat, err)
	}
	started, err := s.StartWorkflowReview(ctx, reviewer.Ticket, project, request, admit)
	if err != nil {
		t.Fatal(err)
	}
	state := func() (string, time.Time) {
		t.Helper()
		var snapshot string
		var current time.Time
		if err := s.Pool.QueryRow(ctx, `SELECT jsonb_build_object(
			'run',to_jsonb(r)-'last_heartbeat_at','issue',to_jsonb(i),'target',to_jsonb(d),
			'review_receipts',(SELECT count(*) FROM bean_v2_review_receipts WHERE run_id=r.run_id),
			'work_notes',(SELECT count(*) FROM bean_v2_work_notes WHERE run_id=r.run_id))::text, r.last_heartbeat_at
			FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
			JOIN bean_v2_deliveries d ON d.delivery_id=r.target_delivery_id WHERE r.run_id=$1`, claim.RunID).
			Scan(&snapshot, &current); err != nil {
			t.Fatal(err)
		}
		return snapshot, current
	}
	unchanged, initial := state()
	refuse(reviewer.Ticket, request, nil, domain.Denied)
	refuse(reviewer.Generation, request, admit, domain.InvalidDeviceTicket)
	refuse(other.Ticket, request, admit, domain.Denied)
	refuse(fixture.executor.Ticket, request, admit, domain.Denied)
	refuse(reviewer.Ticket, request, func(scope domain.WorkflowClaimScope) bool { return scope.Kind == "execute" }, domain.Denied)
	for _, tc := range []struct {
		mutate func(*domain.WorkflowReviewStartRequest)
		want   error
	}{
		{func(r *domain.WorkflowReviewStartRequest) { r.BaseCommit = strings.Repeat("b", 40) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Digest = strings.Repeat("c", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.DeliveryDigest = strings.Repeat("d", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Attempt++ }, domain.Missing},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.RunID = fixture.execution.RunID }, domain.Missing},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Harness = "different-review-harness" }, domain.Denied},
	} {
		changed := request
		tc.mutate(&changed)
		refuse(reviewer.Ticket, changed, admit, tc.want)
	}
	if snapshot, after := state(); snapshot != unchanged || !after.Equal(initial) {
		t.Fatalf("refused heartbeats changed the assigned review or timestamp: %v -> %v", initial, after)
	}

	var before time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	const concurrency = 6
	var receipts [concurrency]domain.WorkflowReviewHeartbeatReceipt
	var failures [concurrency]error
	var group sync.WaitGroup
	begin := make(chan struct{})
	for i := range receipts {
		group.Go(func() {
			<-begin
			receipts[i], failures[i] = s.HeartbeatWorkflowReview(ctx, reviewer.Ticket, project, request, admit)
		})
	}
	close(begin)
	group.Wait()
	var latest time.Time
	for i, receipt := range receipts {
		if failures[i] != nil || !reflect.DeepEqual(receipt.WorkflowReviewStartReceipt, started) || receipt.LastHeartbeatAt.Before(before) ||
			!receipt.LastHeartbeatAt.After(initial) || receipt.LastHeartbeatAt.Location() != time.UTC {
			t.Fatalf("heartbeat %d returned %+v (%v), initial time %v", i, receipt, failures[i], initial)
		}
		if receipt.LastHeartbeatAt.After(latest) {
			latest = receipt.LastHeartbeatAt
		}
	}
	if snapshot, persisted := state(); snapshot != unchanged || !persisted.Equal(latest) {
		t.Fatalf("heartbeats changed review state or failed to commit the newest time: %v, want %v", persisted, latest)
	}
	var future time.Time
	if err := s.Pool.QueryRow(ctx, `UPDATE bean_v2_runs SET last_heartbeat_at=statement_timestamp()+interval '1 hour'
		WHERE run_id=$1 RETURNING last_heartbeat_at`, claim.RunID).Scan(&future); err != nil {
		t.Fatal(err)
	}
	if replay, err := s.HeartbeatWorkflowReview(ctx, reviewer.Ticket, project, request, admit); err != nil ||
		!reflect.DeepEqual(replay.WorkflowReviewStartReceipt, started) || !replay.LastHeartbeatAt.Equal(future) {
		t.Fatalf("a repeated heartbeat moved the stored time backwards: %+v (%v), want %v", replay, err, future)
	}
	decision, err := s.CompleteWorkflowReview(ctx, reviewer.Ticket, domain.WorkflowReviewCompletion{
		ProjectID: project, PlanRevision: claim.PlanRevision, PlanDigest: claim.PlanDigest, IssueID: claim.IssueID,
		RunID: claim.RunID, Attempt: claim.Attempt, DeliveryID: claim.TargetDeliveryID, DeliveryDigest: claim.TargetDeliveryDigest,
		CompletionKey: "heartbeat-review-decision", Verdict: "approved", Reason: "Reviewed the exact candidate.",
	})
	if err != nil || decision.Archived {
		t.Fatalf("completed review: %+v (%v)", decision, err)
	}
	refuse(reviewer.Ticket, request, admit, domain.WrongState)
	if _, persisted := state(); !persisted.Equal(future) {
		t.Fatalf("completed review heartbeat changed: %v, want %v", persisted, future)
	}
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, project, workflowPlanFixture()))
	refuse(reviewer.Ticket, request, admit, domain.Stale)
}

func TestWorkflowReviewHeartbeatCannotReviveLostOrRevokedReview(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	fixture := seedWorkflowReviewClaim(t, s)
	project := fixture.plan.ProjectID
	request := domain.WorkflowReviewStartRequest{Claim: fixture.request, BaseCommit: fixture.plan.Spec.BaseCommit}
	reviewer := pairWorkflowClaimDevice(t, s, "lost-heartbeat-reviewer")
	admit := func(scope domain.WorkflowClaimScope) bool {
		return scope.Kind == "review" && scope.Role == fixture.plan.Spec.Reviewer
	}
	if _, err := s.ClaimWorkflowReview(ctx, reviewer.Ticket, project, request.Claim, admit); err != nil {
		t.Fatal(err)
	}
	started, err := s.StartWorkflowReview(ctx, reviewer.Ticket, project, request, admit)
	if err != nil {
		t.Fatal(err)
	}
	ageHeartbeat := func() time.Time {
		t.Helper()
		var past time.Time
		if err := s.Pool.QueryRow(ctx, `UPDATE bean_v2_runs SET last_heartbeat_at=statement_timestamp()-interval '3 minutes'
			WHERE run_id=$1 RETURNING last_heartbeat_at`, started.RunID).Scan(&past); err != nil {
			t.Fatal(err)
		}
		return past
	}
	past := ageHeartbeat()
	fresh, err := s.HeartbeatWorkflowReview(ctx, reviewer.Ticket, project, request, admit)
	if err != nil || !fresh.LastHeartbeatAt.After(past) {
		t.Fatalf("running review failed to refresh %v: %+v (%v)", past, fresh, err)
	}
	if lost, err := s.ScanWorkflowLoss(ctx, 2*time.Minute, MaxWorkflowLossScanBatch); err != nil || len(lost) != 0 {
		t.Fatalf("fresh heartbeat was treated as lost: %+v (%v)", lost, err)
	}
	past = ageHeartbeat()
	lost, err := s.ScanWorkflowLoss(ctx, 2*time.Minute, MaxWorkflowLossScanBatch)
	if err != nil || len(lost) != 1 || lost[0].RunID != started.RunID || !lost[0].LastHeartbeatAt.Equal(past) {
		t.Fatalf("loss scanner failed to hold expired review: %+v (%v)", lost, err)
	}
	if _, err := s.HeartbeatWorkflowReview(ctx, reviewer.Ticket, project, request, admit); err != domain.WrongState {
		t.Fatalf("lost review accepted a heartbeat: %v", err)
	}
	if err := s.RevokeDevice(ctx, "owner", reviewer.Device, reviewer.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := s.HeartbeatWorkflowReview(ctx, reviewer.Ticket, project, request, admit); err != domain.InvalidDeviceTicket {
		t.Fatalf("revoked Device heartbeat returned %v", err)
	}
	var persisted time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT r.last_heartbeat_at FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
		WHERE r.run_id=$1 AND r.status='needs_check' AND i.status='needs_check'`, started.RunID).Scan(&persisted); err != nil || !persisted.Equal(past) {
		t.Fatalf("held or revoked heartbeat changed the review ledger: %v -> %v (%v)", past, persisted, err)
	}
}
