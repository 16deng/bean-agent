package postgres

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkflowReviewStartBindsClaimAndWritesOneHeartbeat(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	fixture := seedWorkflowReviewClaim(t, s)
	project := fixture.plan.ProjectID
	request := domain.WorkflowReviewStartRequest{Claim: fixture.request, BaseCommit: fixture.plan.Spec.BaseCommit}
	reviewer := pairWorkflowClaimDevice(t, s, "review-start-device")
	other := pairWorkflowClaimDevice(t, s, "unassigned-review-device")
	scope := domain.WorkflowClaimScope{ProjectID: project, Device: reviewer.Device, Generation: reviewer.Generation,
		Harness: request.Claim.Harness, Role: fixture.plan.Spec.Reviewer, Kind: "review"}
	admit := func(actual domain.WorkflowClaimScope) bool { return actual == scope }
	allow := func(domain.WorkflowClaimScope) bool { return true }
	refuse := func(ticket string, r domain.WorkflowReviewStartRequest, policy func(domain.WorkflowClaimScope) bool, want error) {
		t.Helper()
		got, err := s.StartWorkflowReview(ctx, ticket, project, r, policy)
		if err != want || !reflect.DeepEqual(got, domain.WorkflowReviewStartReceipt{}) {
			t.Fatalf("review Start returned %+v and %v, want an empty receipt and %v", got, err, want)
		}
	}
	refuse(reviewer.Ticket, request, admit, domain.Denied)
	claim, err := s.ClaimWorkflowReview(ctx, reviewer.Ticket, project, request.Claim, admit)
	if err != nil {
		t.Fatal(err)
	}
	refuse(reviewer.Ticket, request, nil, domain.Denied)
	refuse(reviewer.Generation, request, allow, domain.InvalidDeviceTicket)
	refuse(other.Ticket, request, allow, domain.Denied)
	refuse(reviewer.Ticket, request, func(scope domain.WorkflowClaimScope) bool { return scope.Role == "developer" }, domain.Denied)
	refuse(fixture.executor.Ticket, request, allow, domain.Denied)
	if err := s.RevokeDevice(ctx, "owner", fixture.executor.Device, fixture.executor.Generation); err != nil {
		t.Fatal(err)
	}
	executorReplacement := pairWorkflowClaimDevice(t, s, fixture.executor.Device)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET worker_device=$2 WHERE run_id=$1`, claim.RunID,
		executorReplacement.Device+":"+executorReplacement.Generation)
	refuse(executorReplacement.Ticket, request, allow, domain.Denied)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET worker_device=$2 WHERE run_id=$1`, claim.RunID, reviewer.Device+":"+strings.Repeat("f", 64))
	refuse(reviewer.Ticket, request, allow, domain.Denied)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET worker_device=$2 WHERE run_id=$1`, claim.RunID, reviewer.Device+":"+reviewer.Generation)
	for _, tc := range []struct {
		change func(*domain.WorkflowReviewStartRequest)
		want   error
	}{
		{func(r *domain.WorkflowReviewStartRequest) { r.BaseCommit = "HEAD" }, domain.Invalid},
		{func(r *domain.WorkflowReviewStartRequest) { r.BaseCommit = strings.Repeat("b", 40) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Digest = strings.Repeat("c", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.DeliveryDigest = strings.Repeat("d", 64) }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.DeliveryID = "different-delivery" }, domain.Stale},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Attempt++ }, domain.Missing},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.RunID = fixture.execution.RunID }, domain.Missing},
		{func(r *domain.WorkflowReviewStartRequest) { r.Claim.Harness = "different-harness" }, domain.Denied},
	} {
		changed := request
		tc.change(&changed)
		refuse(reviewer.Ticket, changed, allow, tc.want)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='ready' WHERE issue_id=$1`, claim.IssueID)
	refuse(reviewer.Ticket, request, admit, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='in_review',current_delivery_id=NULL WHERE issue_id=$1`, claim.IssueID)
	refuse(reviewer.Ticket, request, admit, domain.Stale)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=$2 WHERE issue_id=$1`, claim.IssueID, claim.TargetDeliveryID)
	workflowRunExec(t, s, `INSERT INTO bean_v2_runs (run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,status)
		VALUES ('later-review-start-fixture',$1,$2,'execute','later-fixture',repeat('a',64),'queued')`, claim.IssueID, claim.Attempt+1)
	refuse(reviewer.Ticket, request, admit, domain.WrongState)
	workflowRunExec(t, s, `DELETE FROM bean_v2_runs WHERE run_id='later-review-start-fixture'`)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json='[]' WHERE run_id=$1`, claim.RunID)
	refuse(reviewer.Ticket, request, admit, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json=$2 WHERE run_id=$1`, claim.RunID, claim.UpstreamDeliveries)
	pin := claim.UpstreamDeliveries[0]
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_by=NULL,accepted_at=NULL WHERE delivery_id=$1`, pin.DeliveryID)
	refuse(reviewer.Ticket, request, admit, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_by='owner',accepted_at=statement_timestamp() WHERE delivery_id=$1`, pin.DeliveryID)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running' WHERE run_id=$1`, claim.RunID)
	refuse(reviewer.Ticket, request, admit, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='claimed',last_heartbeat_at=statement_timestamp()-interval '1 hour' WHERE run_id=$1`, claim.RunID)
	refuse(reviewer.Ticket, request, admit, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET last_heartbeat_at=NULL WHERE run_id=$1`, claim.RunID)

	workflowRunExec(t, s, `CREATE TABLE review_start_updates (run_id text, heartbeat timestamptz);
		CREATE FUNCTION audit_review_start() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO review_start_updates VALUES (NEW.run_id,NEW.last_heartbeat_at); RETURN NEW; END; $$;
		CREATE TRIGGER review_start_updates AFTER UPDATE ON bean_v2_runs FOR EACH ROW EXECUTE FUNCTION audit_review_start()`)
	var before, after, heartbeat time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	const concurrency = 6
	var receipts [concurrency]domain.WorkflowReviewStartReceipt
	var failures [concurrency]error
	var group sync.WaitGroup
	begin := make(chan struct{})
	for i := range receipts {
		group.Go(func() {
			<-begin
			receipts[i], failures[i] = s.StartWorkflowReview(ctx, reviewer.Ticket, project, request, admit)
		})
	}
	close(begin)
	group.Wait()
	want := domain.WorkflowReviewStartReceipt{
		WorkflowStartReceipt: domain.WorkflowStartReceipt{
			ProjectID: project, PlanRevision: claim.PlanRevision, PlanDigest: claim.PlanDigest, IssueID: claim.IssueID,
			RunID: claim.RunID, Attempt: claim.Attempt, Harness: claim.Harness, BaseCommit: claim.BaseCommit, Status: "running",
		},
		TargetDeliveryID: claim.TargetDeliveryID, TargetDeliveryDigest: claim.TargetDeliveryDigest,
		TargetRunID: claim.TargetRunID, TargetAttempt: claim.TargetAttempt,
		WritePaths: []string{}, UpstreamDeliveries: claim.UpstreamDeliveries,
	}
	for i, receipt := range receipts {
		if failures[i] != nil || !reflect.DeepEqual(receipt, want) {
			t.Fatalf("concurrent review Start %d returned %+v (%v), want %+v", i, receipt, failures[i], want)
		}
	}
	if err := s.Pool.QueryRow(ctx, `SELECT clock_timestamp(), r.last_heartbeat_at FROM bean_v2_runs r
		JOIN bean_v2_issues i USING(issue_id) WHERE r.run_id=$1 AND r.status='running' AND i.status='in_review'
		AND i.current_delivery_id=$2 AND r.worker_device=$3 AND r.harness=$4`, claim.RunID, claim.TargetDeliveryID,
		reviewer.Device+":"+reviewer.Generation, claim.Harness).Scan(&after, &heartbeat); err != nil || heartbeat.Before(before) || heartbeat.After(after) {
		t.Fatalf("initial PostgreSQL heartbeat %v outside [%v,%v] (%v)", heartbeat, before, after, err)
	}
	if got, err := s.StartWorkflowReview(ctx, reviewer.Ticket, project, request, admit); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("review Start replay returned %+v (%v)", got, err)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM review_start_updates WHERE run_id=$1`, claim.RunID); count != 1 {
		t.Fatalf("concurrent Start and replay wrote %d Run updates, want one", count)
	}
	var persisted time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT last_heartbeat_at FROM bean_v2_runs WHERE run_id=$1`, claim.RunID).Scan(&persisted); err != nil || !persisted.Equal(heartbeat) {
		t.Fatalf("replay changed the heartbeat: %v versus %v (%v)", persisted, heartbeat, err)
	}
	decision, err := s.CompleteWorkflowReview(ctx, reviewer.Ticket, domain.WorkflowReviewCompletion{
		ProjectID: project, PlanRevision: claim.PlanRevision, PlanDigest: claim.PlanDigest, IssueID: claim.IssueID,
		RunID: claim.RunID, Attempt: claim.Attempt, DeliveryID: claim.TargetDeliveryID, DeliveryDigest: claim.TargetDeliveryDigest,
		CompletionKey: "start-review-decision", Verdict: "approved", Reason: "Reviewed the assigned delivery.",
	})
	if err != nil || decision.Archived || decision.DeliveryDigest != claim.TargetDeliveryDigest {
		t.Fatalf("started review did not complete the current target: %+v (%v)", decision, err)
	}
	refuse(reviewer.Ticket, request, admit, domain.WrongState)
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, project, workflowPlanFixture()))
	refuse(reviewer.Ticket, request, admit, domain.Stale)
}

func TestWorkflowReviewStartDoesNotRefreshAnExpiredHeartbeat(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	fixture := seedWorkflowReviewClaim(t, s)
	project := fixture.plan.ProjectID
	request := domain.WorkflowReviewStartRequest{Claim: fixture.request, BaseCommit: fixture.plan.Spec.BaseCommit}
	reviewer := pairWorkflowClaimDevice(t, s, "lost-reviewer")
	admit := func(scope domain.WorkflowClaimScope) bool { return scope.Kind == "review" && scope.Role == "reviewer" }
	if _, err := s.ClaimWorkflowReview(ctx, reviewer.Ticket, project, request.Claim, admit); err != nil {
		t.Fatal(err)
	}
	started, err := s.StartWorkflowReview(ctx, reviewer.Ticket, project, request, admit)
	if err != nil {
		t.Fatal(err)
	}
	var fresh, expired time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT last_heartbeat_at FROM bean_v2_runs WHERE run_id=$1`, started.RunID).Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	if err := s.Pool.QueryRow(ctx, `UPDATE bean_v2_runs SET last_heartbeat_at=statement_timestamp()-interval '3 minutes'
		WHERE run_id=$1 RETURNING last_heartbeat_at`, started.RunID).Scan(&expired); err != nil || !expired.Before(fresh) {
		t.Fatalf("fixture did not age the heartbeat: %v -> %v (%v)", fresh, expired, err)
	}
	if replay, err := s.StartWorkflowReview(ctx, reviewer.Ticket, project, request, admit); err != nil || !reflect.DeepEqual(replay, started) {
		t.Fatalf("expired heartbeat changed the review Start receipt: %+v (%v)", replay, err)
	}
	lost, err := s.ScanWorkflowLoss(ctx, 2*time.Minute, MaxWorkflowLossScanBatch)
	if err != nil || len(lost) != 1 || lost[0].Kind != "review" || lost[0].RunID != started.RunID || !lost[0].LastHeartbeatAt.Equal(expired) {
		t.Fatalf("loss scanner did not observe the original expired heartbeat: %+v (%v)", lost, err)
	}
	if _, err := s.StartWorkflowReview(ctx, reviewer.Ticket, project, request, admit); err != domain.WrongState {
		t.Fatalf("lost review accepted Start replay: %v", err)
	}
	if err := s.RevokeDevice(ctx, "owner", reviewer.Device, reviewer.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartWorkflowReview(ctx, reviewer.Ticket, project, request, admit); err != domain.InvalidDeviceTicket {
		t.Fatalf("revoked review Device returned %v", err)
	}
}
