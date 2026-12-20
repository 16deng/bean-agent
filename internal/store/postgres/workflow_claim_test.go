package postgres

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func pairWorkflowClaimDevice(t *testing.T, s *Store, name string) domain.DeviceSession {
	t.Helper()
	pairing, err := s.PairCode(t.Context(), "owner", name, 300)
	if err != nil {
		t.Fatal(err)
	}
	device, err := s.Redeem(t.Context(), pairing.Code)
	if err != nil {
		t.Fatal(err)
	}
	return device
}

func queueWorkflowClaim(t *testing.T, s *Store, plan domain.WorkflowPlan, issueKey string) (domain.WorkflowRunReceipt, domain.WorkflowClaimRequest) {
	t.Helper()
	queued, err := s.DelegateWorkflowRun(t.Context(), "owner", plan.ProjectID, workflowRunRequest(plan, issueKey, "claim-dispatch"))
	if err != nil {
		t.Fatal(err)
	}
	return queued, domain.WorkflowClaimRequest{RunID: queued.RunID, Revision: plan.Revision, Digest: plan.Digest, Harness: "codex"}
}

func requireWorkflowClaimFault(t *testing.T, s *Store, ticket, projectID string, request domain.WorkflowClaimRequest, admit func(domain.WorkflowClaimScope) bool, want error) {
	t.Helper()
	receipt, err := s.ClaimWorkflowRun(t.Context(), ticket, projectID, request, admit)
	if err != want || !reflect.DeepEqual(receipt, domain.WorkflowClaimReceipt{}) {
		t.Fatalf("claim returned %+v and %v, want an empty receipt and %v", receipt, err, want)
	}
}

func TestWorkflowClaimScopeAndLifecycleReplay(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	spec.BaseCommit = strings.Repeat("b", 40)
	spec.Issues[0].WritePaths = nil
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	otherPlan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, otherWorkflowProject, spec))
	draft := draftWorkflowPlanFixture(t, s, workflowProject, spec)
	queued, request := queueWorkflowClaim(t, s, plan, "z-root")
	device := pairWorkflowClaimDevice(t, s, "worker-a")
	scope := domain.WorkflowClaimScope{
		ProjectID: workflowProject, Device: device.Device, Generation: device.Generation,
		Harness: request.Harness, Role: "developer", Kind: "execute",
	}
	admit := func(actual domain.WorkflowClaimScope) bool { return actual == scope }
	var policyCalls int
	unexpectedPolicy := func(domain.WorkflowClaimScope) bool { policyCalls++; return true }

	requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, request, nil, domain.Denied)
	requireWorkflowClaimFault(t, s, "owner", workflowProject, request, unexpectedPolicy, domain.InvalidDeviceTicket)
	requireWorkflowClaimFault(t, s, device.Generation, workflowProject, request, unexpectedPolicy, domain.InvalidDeviceTicket)
	requireWorkflowClaimFault(t, s, device.Ticket, "proj_missing", request, unexpectedPolicy, domain.Missing)
	requireWorkflowClaimFault(t, s, device.Ticket, otherPlan.ProjectID, request, unexpectedPolicy, domain.Missing)
	mismatch := request
	mismatch.Digest = strings.Repeat("f", 64)
	requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, mismatch, unexpectedPolicy, domain.Stale)
	mismatch = request
	mismatch.Revision, mismatch.Digest = draft.Revision, draft.Digest
	requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, mismatch, unexpectedPolicy, domain.Stale)
	mismatch = request
	mismatch.Harness = "../codex"
	requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, mismatch, unexpectedPolicy, domain.Invalid)
	if policyCalls != 0 {
		t.Fatalf("policy called %d times without valid identity and matching project, revision, and run", policyCalls)
	}
	wrongProject, wrongDevice, wrongGeneration := scope, scope, scope
	wrongHarness, wrongRole, wrongKind := scope, scope, scope
	wrongProject.ProjectID = otherWorkflowProject
	wrongDevice.Device = "worker-b"
	wrongGeneration.Generation = strings.Repeat("e", 64)
	wrongHarness.Harness = "alternate"
	wrongRole.Role = "writer"
	wrongKind.Kind = "review"
	for _, expected := range []domain.WorkflowClaimScope{wrongProject, wrongDevice, wrongGeneration, wrongHarness, wrongRole, wrongKind} {
		requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, request,
			func(actual domain.WorkflowClaimScope) bool { return actual == expected }, domain.Denied)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='pending' WHERE issue_id=$1`, queued.IssueID)
	requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, request, admit, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='ready' WHERE issue_id=$1`, queued.IssueID)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs WHERE run_id=$1 AND status='queued'
		AND worker_device IS NULL AND harness IS NULL`, request.RunID); count != 1 {
		t.Fatal("a rejected claim changed the queued run")
	}

	claimed, err := s.ClaimWorkflowRun(ctx, device.Ticket, workflowProject, request, admit)
	expected := domain.WorkflowClaimReceipt{
		ProjectID: workflowProject, PlanRevision: plan.Revision, PlanDigest: plan.Digest, RunID: queued.RunID,
		Attempt: queued.Attempt, IssueID: queued.IssueID, IssueKey: queued.IssueKey, Kind: queued.Kind,
		Device: device.Device, Generation: device.Generation, Harness: request.Harness, Status: "claimed",
		BaseCommit: spec.BaseCommit, WritePaths: []string{}, UpstreamDeliveries: []domain.WorkflowUpstreamDelivery{},
	}
	if err != nil || !reflect.DeepEqual(claimed, expected) {
		t.Fatalf("claim returned %+v and %v, want %+v", claimed, err, expected)
	}
	encoded, err := json.Marshal(claimed)
	receiptJSON := string(encoded)
	if err != nil || strings.Contains(receiptJSON, device.Ticket) || strings.Contains(receiptJSON, domain.Hash([]byte(device.Ticket))) ||
		!strings.Contains(receiptJSON, `"write_paths":[]`) || !strings.Contains(receiptJSON, `"upstream_deliveries":[]`) {
		t.Fatal("claim receipt leaked credential material or omitted explicit empty arrays")
	}
	replay, err := s.ClaimWorkflowRun(ctx, device.Ticket, workflowProject, request, admit)
	if err != nil || !reflect.DeepEqual(replay, claimed) {
		t.Fatalf("exact replay returned %+v and %v", replay, err)
	}
	requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, request, nil, domain.Denied)
	differentHarness := request
	differentHarness.Harness = "alternate"
	alternateScope := scope
	alternateScope.Harness = differentHarness.Harness
	requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, differentHarness,
		func(actual domain.WorkflowClaimScope) bool { return actual == alternateScope }, domain.WrongState)
	for _, state := range []string{"running", "needs_check"} {
		workflowRunExec(t, s, `UPDATE bean_v2_runs SET status=$2 WHERE run_id=$1`, request.RunID, state)
		requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, request, admit, domain.WrongState)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='claimed' WHERE run_id=$1`, request.RunID)
	if err := s.RevokeDevice(ctx, "owner", device.Device, device.Generation); err != nil {
		t.Fatal(err)
	}
	requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, request, admit, domain.InvalidDeviceTicket)
	replacement := pairWorkflowClaimDevice(t, s, device.Device)
	replacementScope := scope
	replacementScope.Generation = replacement.Generation
	requireWorkflowClaimFault(t, s, replacement.Ticket, workflowProject, request, admit, domain.Denied)
	requireWorkflowClaimFault(t, s, replacement.Ticket, workflowProject, request,
		func(actual domain.WorkflowClaimScope) bool { return actual == replacementScope }, domain.WrongState)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs r JOIN bean_v2_issues i USING (issue_id)
		WHERE r.run_id=$1 AND r.status='claimed' AND r.worker_device=$2 AND r.harness=$3 AND i.status='ready'
		AND r.native_session_id IS NULL AND r.tmux_target IS NULL AND r.last_heartbeat_at IS NULL`,
		request.RunID, device.Device+":"+device.Generation, request.Harness); count != 1 {
		t.Fatal("claim assignment or Issue state changed")
	}
	approveWorkflowPlanFixture(t, s, draft)
	requireWorkflowClaimFault(t, s, replacement.Ticket, workflowProject, request, unexpectedPolicy, domain.Stale)
}

func TestWorkflowClaimPreservesPinsAndExcludesReview(t *testing.T) {
	s := newWorkflowPlanStore(t)
	spec := workflowPlanFixture()
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	pin := seedWorkflowRunDelivery(t, s, plan, "z-root", "upstream", 1, true)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='ready' WHERE project_id=$1 AND plan_revision=$2 AND issue_key='b-dependent'`,
		workflowProject, plan.Revision)
	queued, request := queueWorkflowClaim(t, s, plan, "b-dependent")
	newPin := seedWorkflowRunDelivery(t, s, plan, "z-root", "upstream_new", 2, true)
	device := pairWorkflowClaimDevice(t, s, "worker-a")
	admit := func(domain.WorkflowClaimScope) bool { return true }
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json='[{}]' WHERE run_id=$1`, request.RunID)
	requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, request, admit, domain.BadArtifact)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs WHERE run_id=$1 AND status='queued'
		AND worker_device IS NULL AND harness IS NULL`, request.RunID); count != 1 {
		t.Fatal("invalid claim inputs left a partial assignment")
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json=$2 WHERE run_id=$1`, request.RunID, queued.UpstreamDeliveries)
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_by=NULL,accepted_at=NULL WHERE delivery_id=$1`, pin.DeliveryID)
	requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, request, admit, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_by='owner',accepted_at=now() WHERE delivery_id=$1`, pin.DeliveryID)
	claimed, err := s.ClaimWorkflowRun(t.Context(), device.Ticket, workflowProject, request, admit)
	if err != nil || !reflect.DeepEqual(claimed.UpstreamDeliveries, []domain.WorkflowUpstreamDelivery{pin}) ||
		!reflect.DeepEqual(claimed.WritePaths, spec.Issues[2].WritePaths) {
		t.Fatalf("claim returned %+v and %v, want original pins and approved write paths", claimed, err)
	}
	var stored []domain.WorkflowUpstreamDelivery
	if err := s.Pool.QueryRow(t.Context(), `SELECT upstream_deliveries_json FROM bean_v2_runs WHERE run_id=$1`, queued.RunID).Scan(&stored); err != nil ||
		!reflect.DeepEqual(stored, claimed.UpstreamDeliveries) {
		t.Fatalf("stored pins changed: %+v (%v)", stored, err)
	}
	reviewRun := "run_" + domain.Hash([]byte("review fixture"))
	workflowRunExec(t, s, `INSERT INTO bean_v2_runs (run_id, issue_id, attempt, kind, idempotency_key, request_payload_sha256,
		target_delivery_id, target_delivery_sha256, status) SELECT $2, issue_id, 3, 'review', 'review-key', repeat('a',64),
		delivery_id, delivery_digest, 'queued' FROM bean_v2_deliveries WHERE delivery_id=$1`, newPin.DeliveryID, reviewRun)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='ready' WHERE current_delivery_id=$1`, newPin.DeliveryID)
	request.RunID = reviewRun
	requireWorkflowClaimFault(t, s, device.Ticket, workflowProject, request, admit, domain.WrongState)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs WHERE run_id=$1 AND status='queued'
		AND worker_device IS NULL AND harness IS NULL`, request.RunID); count != 1 {
		t.Fatal("execute claim changed a review run")
	}
}

func TestWorkflowClaimConcurrentDevices(t *testing.T) {
	s := newWorkflowPlanStore(t)
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	_, request := queueWorkflowClaim(t, s, plan, "z-root")
	devices := []domain.DeviceSession{
		pairWorkflowClaimDevice(t, s, "worker-a"),
		pairWorkflowClaimDevice(t, s, "worker-b"),
		pairWorkflowClaimDevice(t, s, "worker-c"),
	}
	type result struct {
		receipt domain.WorkflowClaimReceipt
		err     error
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	start := make(chan struct{})
	results := make(chan result, len(devices))
	for _, device := range devices {
		go func() {
			<-start
			receipt, err := s.ClaimWorkflowRun(ctx, device.Ticket, workflowProject, request, func(scope domain.WorkflowClaimScope) bool {
				return scope == (domain.WorkflowClaimScope{
					ProjectID: workflowProject, Device: device.Device, Generation: device.Generation,
					Harness: request.Harness, Role: "developer", Kind: "execute",
				})
			})
			results <- result{receipt, err}
		}()
	}
	close(start)
	var winners, conflicts int
	var winner domain.WorkflowClaimReceipt
	for range devices {
		got := <-results
		switch {
		case got.err == nil:
			winner = got.receipt
			winners++
		case got.err == domain.WrongState && reflect.DeepEqual(got.receipt, domain.WorkflowClaimReceipt{}):
			conflicts++
		default:
			t.Fatalf("concurrent claim returned %+v and %v", got.receipt, got.err)
		}
	}
	if winners != 1 || conflicts != len(devices)-1 || winner.Status != "claimed" {
		t.Fatalf("concurrent claims returned %d winners, %d conflicts and status %q", winners, conflicts, winner.Status)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs`); count != 1 {
		t.Fatalf("claims generated additional attempts: %d total runs", count)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs WHERE run_id=$1 AND status='claimed'
		AND worker_device=$2 AND harness=$3`, request.RunID, winner.Device+":"+winner.Generation, winner.Harness); count != 1 {
		t.Fatal("database assignment differs from the winning receipt")
	}
}

func TestWorkflowClaimWaitsForDeviceRevocation(t *testing.T) {
	s := newWorkflowPlanStore(t)
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	_, request := queueWorkflowClaim(t, s, plan, "z-root")
	device := pairWorkflowClaimDevice(t, s, "worker-a")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	revocation, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer revocation.Rollback(context.Background())
	if err := lockDeviceLedger(ctx, revocation); err != nil {
		t.Fatal(err)
	}
	if _, err := revocation.Exec(ctx, `UPDATE bean_devices SET revoked_at=clock_timestamp()
		WHERE thread_id=$1 AND device=$2 AND generation=$3`, domain.Thread, device.Device, device.Generation); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := s.ClaimWorkflowRun(ctx, device.Ticket, workflowProject, request, func(domain.WorkflowClaimScope) bool { return true })
		result <- err
	}()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		var waiting bool
		err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE $1=ANY(pg_blocking_pids(pid)) AND query='SELECT latest FROM bean_v2_thread WHERE id=''main'' FOR UPDATE')`,
			revocation.Conn().PgConn().PID()).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("claim returned %v before revocation committed", err)
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := revocation.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != domain.InvalidDeviceTicket {
		t.Fatalf("claim after revocation returned %v, want %v", err, domain.InvalidDeviceTicket)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs WHERE run_id=$1 AND status='queued'
		AND worker_device IS NULL AND harness IS NULL`, request.RunID); count != 1 {
		t.Fatal("claim by the revoked device changed the queued run")
	}
}
