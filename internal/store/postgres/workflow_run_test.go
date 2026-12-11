package postgres

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func workflowRunRequest(plan domain.WorkflowPlan, issueKey, idempotencyKey string) domain.WorkflowRunRequest {
	return domain.WorkflowRunRequest{Revision: plan.Revision, Digest: plan.Digest, IssueKey: issueKey, IdempotencyKey: idempotencyKey}
}

func requireWorkflowRunFault(t *testing.T, s *Store, ctx context.Context, actor, project string, request domain.WorkflowRunRequest, want domain.Fault) {
	t.Helper()
	got, err := s.DelegateWorkflowRun(ctx, actor, project, request)
	if err != want || !reflect.DeepEqual(got, domain.WorkflowRunReceipt{}) {
		t.Fatalf("dispatch %+v as %s: receipt %+v, error %v, want %v", request, actor, got, err, want)
	}
}

func workflowRunExec(t *testing.T, s *Store, sql string, args ...any) {
	t.Helper()
	if _, err := s.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowRunDispatchScopeAndReplay(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	ledgerBefore, err := s.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	left := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	spec := workflowPlanFixture()
	spec.Goal = "Update a different project"
	spec.Issues = spec.Issues[:1]
	right := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, otherWorkflowProject, spec))
	draft := draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture())
	request := workflowRunRequest(left, "z-root", "dispatch-1")
	wrongDigest := request
	wrongDigest.Digest = right.Digest
	invalidKey := request
	invalidKey.IdempotencyKey = "bad key"
	for _, tc := range []struct {
		name, actor, project string
		request              domain.WorkflowRunRequest
		want                 domain.Fault
	}{
		{"worker", "worker", workflowProject, request, domain.Denied},
		{"unknown actor", "unknown", workflowProject, request, domain.Denied},
		{"missing project", "owner", "proj_missing", request, domain.Missing},
		{"invalid project", "owner", "../proj", request, domain.Invalid},
		{"invalid key", "owner", workflowProject, invalidKey, domain.Invalid},
		{"wrong digest", "owner", workflowProject, wrongDigest, domain.Stale},
		{"draft", "main", workflowProject, workflowRunRequest(draft, "z-root", request.IdempotencyKey), domain.Stale},
		{"different project digest", "main", otherWorkflowProject, request, domain.Stale},
		{"issue exists only in another project", "owner", otherWorkflowProject, workflowRunRequest(right, "a-display", request.IdempotencyKey), domain.Missing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireWorkflowRunFault(t, s, t.Context(), tc.actor, tc.project, tc.request, tc.want)
		})
	}
	credential := strings.Repeat("a", 64)
	staleMain := WithMainCredential(ctx, strings.Repeat("b", 64), credential)
	requireWorkflowRunFault(t, s, staleMain, "main", workflowProject, request, domain.Denied)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs`); count != 0 {
		t.Fatalf("refused requests issued %d runs", count)
	}
	issued, err := s.DelegateWorkflowRun(WithMainCredential(ctx, credential, credential), "main", workflowProject, request)
	if err != nil {
		t.Fatal(err)
	}
	if issued.ProjectID != workflowProject || issued.PlanRevision != left.Revision || issued.PlanDigest != left.Digest || issued.IssueKey != request.IssueKey ||
		!strings.HasPrefix(issued.IssueID, "issue_") || !domain.ValidDigest(strings.TrimPrefix(issued.IssueID, "issue_")) ||
		!strings.HasPrefix(issued.RunID, "run_") || !domain.ValidDigest(strings.TrimPrefix(issued.RunID, "run_")) ||
		issued.Attempt != 1 || issued.Kind != "execute" || issued.IdempotencyKey != request.IdempotencyKey ||
		issued.RequestPayloadSHA256 != request.PayloadDigest(workflowProject) || issued.CreatedAt.Before(*left.ApprovedAt) ||
		issued.UpstreamDeliveries == nil || len(issued.UpstreamDeliveries) != 0 {
		t.Fatalf("invalid issuance receipt: %+v", issued)
	}
	var issueStatus, runStatus, rowKind, rowKey, rowDigest string
	var rowAttempt int
	var rowCreated time.Time
	var noAssignment, noReviewTarget bool
	var noPins []domain.WorkflowUpstreamDelivery
	err = s.Pool.QueryRow(ctx, `SELECT i.status, r.status, r.kind, r.idempotency_key, r.request_payload_sha256, r.attempt, r.created_at,
		r.worker_device IS NULL AND r.harness IS NULL AND r.native_session_id IS NULL AND r.tmux_target IS NULL AND r.last_heartbeat_at IS NULL,
		r.target_delivery_id IS NULL AND r.target_delivery_sha256 IS NULL, r.upstream_deliveries_json
		FROM bean_v2_runs r JOIN bean_v2_issues i USING (issue_id) WHERE r.run_id=$1 AND i.issue_id=$2`, issued.RunID, issued.IssueID).Scan(
		&issueStatus, &runStatus, &rowKind, &rowKey, &rowDigest, &rowAttempt, &rowCreated, &noAssignment, &noReviewTarget, &noPins)
	if err != nil || issueStatus != "ready" || runStatus != "queued" || rowKind != issued.Kind || rowKey != issued.IdempotencyKey ||
		rowDigest != issued.RequestPayloadSHA256 || rowAttempt != issued.Attempt || !rowCreated.Equal(issued.CreatedAt) || !noAssignment || !noReviewTarget ||
		!reflect.DeepEqual(noPins, issued.UpstreamDeliveries) {
		t.Fatalf("invalid queue row: issue/run %q/%q, kind/key/digest %q/%q/%q, attempt %d, created %s, unassigned %t, no review target %t, pins %#v (%v)",
			issueStatus, runStatus, rowKind, rowKey, rowDigest, rowAttempt, rowCreated, noAssignment, noReviewTarget, noPins, err)
	}
	differentKey := request
	differentKey.IdempotencyKey = "dispatch-2"
	requireWorkflowRunFault(t, s, ctx, "owner", workflowProject, wrongDigest, domain.KeyConflict)
	wrongDigest.IdempotencyKey = differentKey.IdempotencyKey
	requireWorkflowRunFault(t, s, ctx, "owner", workflowProject, wrongDigest, domain.Stale)
	requireWorkflowRunFault(t, s, ctx, "owner", workflowProject, differentKey, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET request_payload_sha256=repeat('f',64), status='needs_check' WHERE run_id=$1`, issued.RunID)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='needs_check' WHERE issue_id=$1`, issued.IssueID)
	requireWorkflowRunFault(t, s, ctx, "owner", workflowProject, request, domain.KeyConflict)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET request_payload_sha256=$2 WHERE run_id=$1`, issued.RunID, issued.RequestPayloadSHA256)
	requireWorkflowRunFault(t, s, staleMain, "main", workflowProject, request, domain.Denied)
	requireWorkflowRunFault(t, s, ctx, "owner", workflowProject, differentKey, domain.WrongState)
	replay, err := s.DelegateWorkflowRun(ctx, "owner", workflowProject, request)
	if err != nil || !reflect.DeepEqual(replay, issued) {
		t.Fatalf("replay after needs_check: %+v (%v), want %+v", replay, err, issued)
	}
	for _, tc := range []struct {
		plan  domain.WorkflowPlan
		issue string
	}{{left, "a-display"}, {right, "z-root"}} {
		fresh, err := s.DelegateWorkflowRun(ctx, "owner", tc.plan.ProjectID, workflowRunRequest(tc.plan, tc.issue, request.IdempotencyKey))
		if err != nil || fresh.RunID == issued.RunID || fresh.IssueID == issued.IssueID || fresh.RequestPayloadSHA256 == issued.RequestPayloadSHA256 {
			t.Fatalf("independent issue key namespace: %+v (%v)", fresh, err)
		}
	}
	current := approveWorkflowPlanFixture(t, s, draft)
	replay, err = s.DelegateWorkflowRun(ctx, "owner", workflowProject, request)
	if err != nil || !reflect.DeepEqual(replay, issued) {
		t.Fatalf("replay after plan supersession: %+v (%v), want %+v", replay, err, issued)
	}
	oldConflict := request
	oldConflict.Digest = domain.Hash([]byte("a different request for the superseded revision"))
	requireWorkflowRunFault(t, s, ctx, "owner", workflowProject, oldConflict, domain.KeyConflict)
	requireWorkflowRunFault(t, s, staleMain, "main", workflowProject, request, domain.Denied)
	requireWorkflowRunFault(t, s, ctx, "owner", workflowProject, differentKey, domain.Stale)
	fresh, err := s.DelegateWorkflowRun(ctx, "main", workflowProject, workflowRunRequest(current, request.IssueKey, request.IdempotencyKey))
	if err != nil || fresh.RunID == issued.RunID || fresh.IssueID == issued.IssueID || fresh.RequestPayloadSHA256 == issued.RequestPayloadSHA256 {
		t.Fatalf("new approval issuance: %+v (%v)", fresh, err)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs`); count != 4 {
		t.Fatalf("wrote %d runs, want 4 independent issue runs", count)
	}
	ledgerAfter, err := s.Status(ctx)
	if err != nil || ledgerAfter != ledgerBefore {
		t.Fatalf("legacy ledger changed: before %+v, after %+v (%v)", ledgerBefore, ledgerAfter, err)
	}
}

func seedWorkflowRunDelivery(t *testing.T, s *Store, plan domain.WorkflowPlan, issueKey, deliveryID string, attempt int, accepted bool) domain.WorkflowUpstreamDelivery {
	t.Helper()
	var issueID string
	if err := s.Pool.QueryRow(t.Context(), `SELECT issue_id FROM bean_v2_issues WHERE project_id=$1 AND plan_revision=$2 AND issue_key=$3`,
		plan.ProjectID, plan.Revision, issueKey).Scan(&issueID); err != nil {
		t.Fatal(err)
	}
	runID := "fixture_" + deliveryID
	workflowRunExec(t, s, `INSERT INTO bean_v2_runs (run_id, issue_id, attempt, kind, idempotency_key, request_payload_sha256, status)
		VALUES ($1,$2,$3,'execute',$1,repeat('a',64),'completed')`, runID, issueID, attempt)
	digest := domain.Hash([]byte(deliveryID))
	workflowRunExec(t, s, `INSERT INTO bean_v2_deliveries
		(delivery_id,run_id,issue_id,attempt,completion_key,payload_sha256,patch_text,patch_sha256,delivery_digest,checks_json,summary,accepted_by,accepted_at)
		VALUES ($1,$2,$3,$4,$1,repeat('b',64),'patch fixture',repeat('c',64),$5,'[]','delivery fixture',
			CASE WHEN $6::boolean THEN 'owner' END,CASE WHEN $6 THEN statement_timestamp() END)`, deliveryID, runID, issueID, attempt, digest, accepted)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=$2, status='accepted' WHERE issue_id=$1`, issueID, deliveryID)
	return domain.WorkflowUpstreamDelivery{IssueKey: issueKey, DeliveryID: deliveryID, Digest: digest}
}

func TestWorkflowRunDispatchPinsAcceptedDeliveries(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	spec.Issues[2].DependsOn = []string{"z-root", "a-display"}
	previous := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	current := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	other := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, otherWorkflowProject, spec))
	for _, tc := range []struct {
		plan   domain.WorkflowPlan
		suffix string
	}{{previous, "previous"}, {other, "other"}} {
		seedWorkflowRunDelivery(t, s, tc.plan, "z-root", "z_"+tc.suffix, 1, true)
		seedWorkflowRunDelivery(t, s, tc.plan, "a-display", "a_"+tc.suffix, 1, true)
	}
	request := workflowRunRequest(current, "b-dependent", "dispatch-deps")
	refuse := func() { requireWorkflowRunFault(t, s, ctx, "owner", workflowProject, request, domain.WrongState) }
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='ready' WHERE project_id=$1 AND plan_revision=$2 AND issue_key=$3`,
		workflowProject, current.Revision, request.IssueKey)
	refuse()
	previousZ := seedWorkflowRunDelivery(t, s, current, "z-root", "z_old", 1, true)
	currentZ := seedWorkflowRunDelivery(t, s, current, "z-root", "z_current", 2, false)
	currentA := seedWorkflowRunDelivery(t, s, current, "a-display", "a_current", 1, true)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_by='owner' WHERE delivery_id=$1`, currentZ.DeliveryID)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_by=NULL, accepted_at=statement_timestamp() WHERE delivery_id=$1`, currentZ.DeliveryID)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_by='main' WHERE delivery_id=$1`, currentZ.DeliveryID)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_by='owner' WHERE delivery_id=$1`, currentZ.DeliveryID)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='ready' WHERE current_delivery_id=$1`, currentA.DeliveryID)
	refuse()
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='accepted' WHERE current_delivery_id=$1`, currentA.DeliveryID)
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs r JOIN bean_v2_issues i USING (issue_id)
		WHERE i.project_id=$1 AND i.plan_revision=$2 AND i.issue_key=$3`, workflowProject, current.Revision, request.IssueKey); count != 0 {
		t.Fatalf("unsatisfied dependencies issued %d downstream runs", count)
	}
	issued, err := s.DelegateWorkflowRun(ctx, "owner", workflowProject, request)
	want := []domain.WorkflowUpstreamDelivery{currentZ, currentA}
	if err != nil || !reflect.DeepEqual(issued.UpstreamDeliveries, want) {
		t.Fatalf("pinned deliveries: %+v (%v), want %+v", issued.UpstreamDeliveries, err, want)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=$2, status='rework' WHERE current_delivery_id=$1`, currentZ.DeliveryID, previousZ.DeliveryID)
	replay, err := s.DelegateWorkflowRun(ctx, "main", workflowProject, request)
	if err != nil || !reflect.DeepEqual(replay, issued) {
		t.Fatalf("replay with newer upstream state: %+v (%v), want %+v", replay, err, issued)
	}
	var stored []domain.WorkflowUpstreamDelivery
	if err := s.Pool.QueryRow(ctx, `SELECT upstream_deliveries_json FROM bean_v2_runs WHERE run_id=$1`, issued.RunID).Scan(&stored); err != nil || !reflect.DeepEqual(stored, want) {
		t.Fatalf("stored pins: %+v (%v), want %+v", stored, err, want)
	}

	spec.Acceptor = "main"
	mainPlan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	mainZ := seedWorkflowRunDelivery(t, s, mainPlan, "z-root", "z_main", 1, true)
	mainA := seedWorkflowRunDelivery(t, s, mainPlan, "a-display", "a_main", 1, true)
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_by='main' WHERE delivery_id=$1`, mainZ.DeliveryID)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='ready' WHERE project_id=$1 AND plan_revision=$2 AND issue_key=$3`,
		workflowProject, mainPlan.Revision, request.IssueKey)
	issued, err = s.DelegateWorkflowRun(ctx, "owner", workflowProject, workflowRunRequest(mainPlan, request.IssueKey, request.IdempotencyKey))
	if want := []domain.WorkflowUpstreamDelivery{mainZ, mainA}; err != nil || !reflect.DeepEqual(issued.UpstreamDeliveries, want) {
		t.Fatalf("pins with main as designated acceptor: %+v (%v), want %+v", issued.UpstreamDeliveries, err, want)
	}
}

func TestWorkflowRunDispatchFencesMainHandoff(t *testing.T) {
	s := newWorkflowPlanStore(t)
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	request := workflowRunRequest(plan, "z-root", "dispatch-handoff")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	oldToken, newToken := strings.Repeat("a", 64), strings.Repeat("b", 64)
	handoff, err := s.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer handoff.Rollback(ctx)
	if err := lockThread(ctx, handoff); err != nil {
		t.Fatal(err)
	}
	if _, err := handoff.Exec(ctx, `INSERT INTO bean_main_terms (epoch,name,token_sha) VALUES (1,'main',$1),(2,'new-main',$2)`, oldToken, newToken); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := s.DelegateWorkflowRun(WithMainCredential(ctx, oldToken, oldToken), "main", workflowProject, request)
		result <- err
	}()
	checks := time.NewTicker(5 * time.Millisecond)
	defer checks.Stop()
	for {
		var waiting bool
		err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE $1=ANY(pg_blocking_pids(pid)) AND query='SELECT id FROM bean_thread FOR UPDATE')`, handoff.Conn().PgConn().PID()).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("old main dispatched before the credential handoff committed: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-checks.C:
		}
	}
	if err := handoff.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != domain.Denied {
		t.Fatalf("old main dispatch after the handoff committed: %v", err)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs`); count != 0 {
		t.Fatalf("revoked main queued %d runs", count)
	}
	if _, err := s.DelegateWorkflowRun(WithMainCredential(ctx, newToken, oldToken), "main", workflowProject, request); err != nil {
		t.Fatalf("active main dispatch: %v", err)
	}
}

func TestWorkflowRunConcurrentIssuance(t *testing.T) {
	s := newWorkflowPlanStore(t)
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	type result struct {
		receipt domain.WorkflowRunReceipt
		err     error
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	concurrent := func(issue string, keys ...string) <-chan result {
		start := make(chan struct{})
		results := make(chan result, len(keys))
		for _, key := range keys {
			go func() {
				<-start
				receipt, err := s.DelegateWorkflowRun(ctx, "owner", workflowProject, workflowRunRequest(plan, issue, key))
				results <- result{receipt, err}
			}()
		}
		close(start)
		return results
	}
	keys := []string{"same", "same", "same", "same", "same", "same", "same", "same"}
	results := concurrent("z-root", keys...)
	first := <-results
	if first.err != nil || first.receipt.RunID == "" {
		t.Fatalf("first concurrent issuance: %+v", first)
	}
	for range keys[1:] {
		got := <-results
		if got.err != nil || !reflect.DeepEqual(got.receipt, first.receipt) {
			t.Fatalf("concurrent replay: %+v, want %+v", got, first)
		}
	}
	results = concurrent("a-display", "one", "two", "three", "four")
	var success, refused int
	for range 4 {
		got := <-results
		switch {
		case got.err == nil && got.receipt.RunID != "":
			success++
		case got.err == domain.WrongState && reflect.DeepEqual(got.receipt, domain.WorkflowRunReceipt{}):
			refused++
		default:
			t.Fatalf("concurrent different key: %+v", got)
		}
	}
	if success != 1 || refused != 3 {
		t.Fatalf("concurrent different keys: %d successes, %d refusals", success, refused)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs WHERE status='queued' AND kind='execute' AND attempt=1`); count != 2 {
		t.Fatalf("concurrent dispatch queued %d initial execute runs, want 2", count)
	}
}
