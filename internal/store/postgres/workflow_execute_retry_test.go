package postgres

import (
	"bytes"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func seedWorkflowExecuteRetry(t *testing.T, s *Store) (domain.WorkflowExecuteRetryRequest, domain.WorkflowRunReceipt, domain.DeviceSession) {
	t.Helper()
	ctx := t.Context()
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	// Upstream acceptance, worker start and heartbeat are fixture state.
	seedWorkflowRunDelivery(t, s, plan, "z-root", "signed-original-retry-input", 1, true)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='ready' WHERE project_id=$1 AND plan_revision=$2 AND issue_key='b-dependent'`, plan.ProjectID, plan.Revision)
	run, err := s.DelegateWorkflowRun(ctx, "owner", plan.ProjectID, workflowRunRequest(plan, "b-dependent", "queue-original"))
	if err != nil {
		t.Fatal(err)
	}
	worker := workflowKnowledgeDevice(t, s, "lost-retry-worker")
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running',worker_device=$2,harness='fixture-linux',
		last_heartbeat_at=statement_timestamp()-interval '1 hour' WHERE run_id=$1`, run.RunID, worker.Device+":"+worker.Generation)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='running' WHERE issue_id=$1`, run.IssueID)
	lost, err := s.ScanWorkflowLoss(ctx, time.Minute, 1)
	if err != nil || len(lost) != 1 || lost[0].RunID != run.RunID {
		t.Fatalf("lost execute fixture: %+v (%v)", lost, err)
	}
	return domain.WorkflowExecuteRetryRequest{
		WorkflowRunRequest: workflowRunRequest(plan, run.IssueKey, "owner-check-1"),
		BaseCommit:         plan.Spec.BaseCommit, PreviousRunID: run.RunID, PreviousAttempt: run.Attempt,
		WorkerStopped: true, StoppedEvidence: "已核查。The previous process exited on the fixture host.",
	}, run, worker
}

func requireWorkflowExecuteRetryFault(t *testing.T, s *Store, actor, projectID string, request domain.WorkflowExecuteRetryRequest, want domain.Fault) {
	t.Helper()
	got, err := s.RetryWorkflowExecute(t.Context(), actor, projectID, request)
	if err != want || !reflect.DeepEqual(got, domain.WorkflowExecuteRetryReceipt{}) {
		t.Fatalf("retry returned %+v (%v), want empty result and %v", got, err, want)
	}
}

func TestWorkflowExecuteRetryQueuesOnceAndPreservesLateEvidence(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	request, old, originalWorker := seedWorkflowExecuteRetry(t, s)
	snapshot := func() []byte {
		t.Helper()
		var got []byte
		if err := s.Pool.QueryRow(ctx, `SELECT to_jsonb(r) FROM bean_v2_runs r WHERE run_id=$1`, old.RunID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := snapshot()
	var receipts [6]domain.WorkflowExecuteRetryReceipt
	var failures [6]error
	start := make(chan struct{})
	var workers sync.WaitGroup
	for i := range receipts {
		workers.Go(func() {
			<-start
			receipts[i], failures[i] = s.RetryWorkflowExecute(ctx, "owner", workflowProject, request)
		})
	}
	close(start)
	workers.Wait()
	for i, got := range receipts {
		if failures[i] != nil || !reflect.DeepEqual(got, receipts[0]) {
			t.Fatalf("same-key retry %d: %+v (%v)", i, got, failures[i])
		}
	}
	receipt := receipts[0]
	if receipt.ProjectID != old.ProjectID || receipt.PlanRevision != old.PlanRevision || receipt.PlanDigest != old.PlanDigest ||
		receipt.IssueID != old.IssueID || receipt.IssueKey != old.IssueKey || receipt.RunID == "" || receipt.RunID == old.RunID ||
		receipt.PreviousRunID != old.RunID || receipt.PreviousAttempt != old.Attempt || receipt.Attempt != old.Attempt+1 ||
		receipt.Kind != "execute" || receipt.BaseCommit != request.BaseCommit || receipt.IdempotencyKey != request.IdempotencyKey ||
		receipt.RequestPayloadSHA256 != request.PayloadDigest(workflowProject) || !slices.Equal(receipt.UpstreamDeliveries, old.UpstreamDeliveries) ||
		receipt.CheckedBy != "owner" || receipt.StoppedEvidence != request.StoppedEvidence || receipt.CheckedAt.IsZero() ||
		!receipt.CheckedAt.Equal(receipt.CreatedAt) {
		t.Fatalf("retry receipt %+v", receipt)
	}
	requireWorkflowLossStates(t, s, old.RunID, "needs_check", "ready")
	requireWorkflowLossStates(t, s, receipt.RunID, "queued", "ready")
	if !bytes.Equal(before, snapshot()) {
		t.Fatal("retry modified the previous Run")
	}
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_execute_retry_receipts WHERE previous_run_id=$1 AND previous_attempt=$2
		AND next_run_id=$3 AND next_attempt=$4 AND checked_by='owner' AND stopped_evidence=$5 AND base_commit=$6`,
		old.RunID, old.Attempt, receipt.RunID, receipt.Attempt, request.StoppedEvidence, request.BaseCommit); n != 1 {
		t.Fatalf("persisted %d matching audit receipts", n)
	}
	for _, change := range []func(*domain.WorkflowExecuteRetryRequest){
		func(r *domain.WorkflowExecuteRetryRequest) { r.StoppedEvidence += " Changed." },
		func(r *domain.WorkflowExecuteRetryRequest) { r.BaseCommit = strings.Repeat("b", 40) },
		func(r *domain.WorkflowExecuteRetryRequest) { r.PreviousRunID = "different-run" },
		func(r *domain.WorkflowExecuteRetryRequest) { r.PreviousAttempt++ },
		func(r *domain.WorkflowExecuteRetryRequest) { r.Digest = strings.Repeat("f", 64) },
	} {
		changed := request
		change(&changed)
		requireWorkflowExecuteRetryFault(t, s, "owner", workflowProject, changed, domain.KeyConflict)
	}

	replacement := workflowKnowledgeDevice(t, s, "retry-replacement-worker")
	claim, err := s.ClaimWorkflowRun(ctx, replacement.Ticket, workflowProject,
		domain.WorkflowClaimRequest{Revision: receipt.PlanRevision, Digest: receipt.PlanDigest, RunID: receipt.RunID, Harness: "fixture-linux"},
		func(scope domain.WorkflowClaimScope) bool { return scope.Device == replacement.Device })
	if err != nil || claim.RunID != receipt.RunID || claim.Attempt != receipt.Attempt || claim.Status != "claimed" ||
		!slices.Equal(claim.UpstreamDeliveries, old.UpstreamDeliveries) {
		t.Fatalf("claim retry: %+v (%v)", claim, err)
	}
	late := domain.WorkflowExecuteCompletion{
		ProjectID: old.ProjectID, PlanRevision: old.PlanRevision, PlanDigest: old.PlanDigest,
		IssueID: old.IssueID, RunID: old.RunID, Attempt: old.Attempt, CompletionKey: "late-original-retry",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{
			PatchText: "diff --git a/src/sample.go b/src/sample.go\n--- a/src/sample.go\n+++ b/src/sample.go\n@@ -1 +1 @@\n-before\n+after\n",
			Summary:   "Late fixture patch", Checks: []domain.WorkflowCheckResult{},
		},
		WorkNote: "Late fixture note",
	}
	validate := func(base string, paths []string, patch string) error {
		if base != request.BaseCommit || !slices.Equal(paths, []string{"src/sample.go"}) || patch != late.PatchText {
			return domain.BadArtifact
		}
		return nil
	}
	archived, err := s.CompleteWorkflowExecute(ctx, originalWorker.Ticket, late, validate)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.CompleteWorkflowExecute(ctx, originalWorker.Ticket, late, validate)
	if err != nil || again != archived {
		t.Fatalf("late execute replay: %+v (%v)", again, err)
	}
	delivery, err := s.WorkflowDelivery(ctx, "owner", workflowProject, archived.DeliveryID)
	if err != nil || delivery.Current || delivery.Attempt != old.Attempt || delivery.RunID != old.RunID || delivery.PatchText != late.PatchText {
		t.Fatalf("late delivery escaped its old attempt: %+v (%v)", delivery, err)
	}
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_work_notes WHERE run_id=$1 AND note_id=$2 AND body=$3`,
		old.RunID, archived.WorkNoteID, late.WorkNote); n != 1 {
		t.Fatalf("late completion left %d matching work notes", n)
	}
	requireWorkflowLossStates(t, s, receipt.RunID, "claimed", "ready")
	if !bytes.Equal(before, snapshot()) {
		t.Fatal("late evidence altered the old Run")
	}
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	replayed, err := s.RetryWorkflowExecute(ctx, "owner", workflowProject, request)
	if err != nil || !reflect.DeepEqual(replayed, receipt) {
		t.Fatalf("superseded retry receipt changed: %+v (%v)", replayed, err)
	}
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs WHERE issue_id=$1`, old.IssueID); n != 2 {
		t.Fatalf("expected original attempt and one replacement, found %d", n)
	}
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_runs`); n != 0 {
		t.Fatalf("retry changed %d legacy Runs", n)
	}
}

func TestWorkflowExecuteRetryDifferentKeysHaveOneWinner(t *testing.T) {
	s := newWorkflowPlanStore(t)
	request, old, _ := seedWorkflowExecuteRetry(t, s)
	request.StoppedEvidence = strings.Repeat("界", 170) + "ab"
	other := request
	other.IdempotencyKey = "owner-check-2"
	var receipts [2]domain.WorkflowExecuteRetryReceipt
	var failures [2]error
	start := make(chan struct{})
	var workers sync.WaitGroup
	for i, input := range []domain.WorkflowExecuteRetryRequest{request, other} {
		workers.Go(func() {
			<-start
			receipts[i], failures[i] = s.RetryWorkflowExecute(t.Context(), "owner", workflowProject, input)
		})
	}
	close(start)
	workers.Wait()
	winners := 0
	for i, err := range failures {
		switch err {
		case nil:
			winners++
			if receipts[i].PreviousRunID != old.RunID || receipts[i].Attempt != old.Attempt+1 {
				t.Fatalf("incorrect winning receipt: %+v", receipts[i])
			}
		case domain.WrongState:
			if !reflect.DeepEqual(receipts[i], domain.WorkflowExecuteRetryReceipt{}) {
				t.Fatalf("losing request returned %+v", receipts[i])
			}
		default:
			t.Fatalf("unexpected retry result: %v", err)
		}
	}
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_execute_retry_receipts`); winners != 1 || n != 1 {
		t.Fatalf("concurrent retries returned %d winners and saved %d receipts", winners, n)
	}
}

func TestWorkflowExecuteRetryFencesApprovedScopeAndPins(t *testing.T) {
	s := newWorkflowPlanStore(t)
	request, old, _ := seedWorkflowExecuteRetry(t, s)
	for _, actor := range []string{"main", "worker", "observer"} {
		requireWorkflowExecuteRetryFault(t, s, actor, workflowProject, request, domain.Denied)
	}
	requireWorkflowExecuteRetryFault(t, s, "owner", otherWorkflowProject, request, domain.Stale)
	for _, tc := range []struct {
		name   string
		change func(*domain.WorkflowExecuteRetryRequest)
		want   domain.Fault
	}{
		{"without stopped confirmation", func(r *domain.WorkflowExecuteRetryRequest) { r.WorkerStopped = false }, domain.Invalid},
		{"blank evidence", func(r *domain.WorkflowExecuteRetryRequest) { r.StoppedEvidence = " \u200b " }, domain.Invalid},
		{"standalone combining mark", func(r *domain.WorkflowExecuteRetryRequest) { r.StoppedEvidence = "\u0301" }, domain.Invalid},
		{"oversized evidence", func(r *domain.WorkflowExecuteRetryRequest) { r.StoppedEvidence = strings.Repeat("界", 171) }, domain.Invalid},
		{"control in evidence", func(r *domain.WorkflowExecuteRetryRequest) { r.StoppedEvidence = "stopped\x00" }, domain.Invalid},
		{"invalid evidence UTF-8", func(r *domain.WorkflowExecuteRetryRequest) { r.StoppedEvidence = "stopped\xff" }, domain.Invalid},
		{"wrong base", func(r *domain.WorkflowExecuteRetryRequest) { r.BaseCommit = strings.Repeat("f", 40) }, domain.Stale},
		{"wrong plan digest", func(r *domain.WorkflowExecuteRetryRequest) { r.Digest = strings.Repeat("f", 64) }, domain.Stale},
		{"wrong revision", func(r *domain.WorkflowExecuteRetryRequest) { r.Revision++ }, domain.Stale},
		{"wrong Issue", func(r *domain.WorkflowExecuteRetryRequest) { r.IssueKey = "unknown-issue" }, domain.Missing},
		{"wrong previous Run", func(r *domain.WorkflowExecuteRetryRequest) { r.PreviousRunID = "another-run" }, domain.WrongAttempt},
		{"wrong previous attempt", func(r *domain.WorkflowExecuteRetryRequest) { r.PreviousAttempt++ }, domain.WrongAttempt},
		{"existing dispatch key", func(r *domain.WorkflowExecuteRetryRequest) { r.IdempotencyKey = old.IdempotencyKey }, domain.KeyConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := request
			tc.change(&changed)
			requireWorkflowExecuteRetryFault(t, s, "owner", workflowProject, changed, tc.want)
		})
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running' WHERE run_id=$1`, old.RunID)
	requireWorkflowExecuteRetryFault(t, s, "owner", workflowProject, request, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='needs_check' WHERE run_id=$1`, old.RunID)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='running' WHERE issue_id=$1`, old.IssueID)
	requireWorkflowExecuteRetryFault(t, s, "owner", workflowProject, request, domain.WrongState)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='needs_check', write_paths=ARRAY['broader'] WHERE issue_id=$1`, old.IssueID)
	requireWorkflowExecuteRetryFault(t, s, "owner", workflowProject, request, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET write_paths=ARRAY['src/sample.go'], checks_json='[["different-check"]]' WHERE issue_id=$1`, old.IssueID)
	requireWorkflowExecuteRetryFault(t, s, "owner", workflowProject, request, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET checks_json='[]' WHERE issue_id=$1`, old.IssueID)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json='[]' WHERE run_id=$1`, old.RunID)
	requireWorkflowExecuteRetryFault(t, s, "owner", workflowProject, request, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json=$2 WHERE run_id=$1`, old.RunID, old.UpstreamDeliveries)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='needs_check' WHERE project_id=$1 AND plan_revision=$2 AND issue_key='z-root'`, old.ProjectID, old.PlanRevision)
	requireWorkflowExecuteRetryFault(t, s, "owner", workflowProject, request, domain.WrongState)
	seedWorkflowRunDelivery(t, s, domain.WorkflowPlan{ProjectID: old.ProjectID, Revision: old.PlanRevision}, "z-root", "a-new-accepted-version", 2, true)
	requireWorkflowExecuteRetryFault(t, s, "owner", workflowProject, request, domain.BadArtifact)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=$3 WHERE project_id=$1 AND plan_revision=$2 AND issue_key='z-root'`,
		old.ProjectID, old.PlanRevision, old.UpstreamDeliveries[0].DeliveryID)
	workflowRunExec(t, s, `INSERT INTO bean_v2_runs (run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,status)
		VALUES ('later-run-fixture',$1,$2,'execute','later-run-fixture',repeat('a',64),'queued')`, old.IssueID, old.Attempt+1)
	requireWorkflowExecuteRetryFault(t, s, "owner", workflowProject, request, domain.WrongAttempt)
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	requireWorkflowExecuteRetryFault(t, s, "owner", workflowProject, request, domain.Stale)
	if n := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_execute_retry_receipts`); n != 0 {
		t.Fatalf("refused checks wrote %d receipts", n)
	}
	requireWorkflowLossStates(t, s, old.RunID, "needs_check", "needs_check")
}

func TestWorkflowExecuteRetryRejectsLostReview(t *testing.T) {
	s := newWorkflowPlanStore(t)
	review, _, _ := seedReviewCompletion(t, s)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET last_heartbeat_at=statement_timestamp()-interval '1 hour' WHERE run_id=$1`, review.RunID)
	lost, err := s.ScanWorkflowLoss(t.Context(), time.Minute, 1)
	if err != nil || len(lost) != 1 || lost[0].RunID != review.RunID {
		t.Fatalf("lost review fixture: %+v (%v)", lost, err)
	}
	request := domain.WorkflowExecuteRetryRequest{
		WorkflowRunRequest: domain.WorkflowRunRequest{Revision: review.PlanRevision, Digest: review.PlanDigest, IssueKey: "z-root", IdempotencyKey: "retry-review-fixture"},
		BaseCommit:         workflowPlanFixture().BaseCommit, PreviousRunID: review.RunID, PreviousAttempt: review.Attempt,
		WorkerStopped: true, StoppedEvidence: "The review process has exited.",
	}
	requireWorkflowExecuteRetryFault(t, s, "owner", review.ProjectID, request, domain.WrongState)
	requireWorkflowLossStates(t, s, review.RunID, "needs_check", "needs_check")
}

func TestWorkflowExecuteRetryRollsBackAuditAndNewRunTogether(t *testing.T) {
	s := newWorkflowPlanStore(t)
	request, old, _ := seedWorkflowExecuteRetry(t, s)
	workflowRunExec(t, s, `ALTER TABLE bean_v2_issues ADD CHECK (issue_key <> 'b-dependent' OR status <> 'ready')`)
	receipt, err := s.RetryWorkflowExecute(t.Context(), "owner", workflowProject, request)
	if err == nil || !reflect.DeepEqual(receipt, domain.WorkflowExecuteRetryReceipt{}) {
		t.Fatalf("failed transition returned %+v (%v)", receipt, err)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs WHERE issue_id=$1`, old.IssueID); count != 1 {
		t.Fatalf("failed adjudication left %d Runs", count)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_execute_retry_receipts`); count != 0 {
		t.Fatalf("failed adjudication left %d audit rows", count)
	}
	requireWorkflowLossStates(t, s, old.RunID, "needs_check", "needs_check")
}

func TestWorkflowExecuteRetryMigrationUpgradesConcurrently(t *testing.T) {
	const added = "zzz_rd02_zzz_execute_retry_receipts.sql"
	conn := newMigrationConn(t)
	ctx := t.Context()
	names, err := fs.Glob(migrations, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	prior := make(fstest.MapFS)
	for _, name := range names {
		if name >= added {
			continue
		}
		body, err := migrations.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		prior[name] = &fstest.MapFile{Data: body}
	}
	if err := runMigrationFiles(ctx, conn, prior); err != nil {
		t.Fatal(err)
	}
	var schema string
	if err := conn.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	config := conn.Config()
	config.RuntimeParams["search_path"] = schema
	other, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(ctx)
	if _, err := conn.Exec(ctx, `INSERT INTO bean_events(kind, actor, detail) VALUES ('commented','owner','preserve fixture')`); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var workers sync.WaitGroup
	var failures [2]error
	for i, connection := range []*pgx.Conn{conn, other} {
		workers.Go(func() {
			<-start
			failures[i] = runMigrationFiles(ctx, connection, migrations)
		})
	}
	close(start)
	workers.Wait()
	for i, err := range failures {
		if err != nil {
			t.Fatalf("concurrent migration %d: %v", i, err)
		}
	}
	for name, file := range prior {
		requireMigrationCompatReceipt(t, conn, name, string(file.Data), "applied")
	}
	body, err := migrations.ReadFile(added)
	if err != nil {
		t.Fatal(err)
	}
	requireMigrationCompatReceipt(t, conn, added, string(body), "applied")
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM bean_events WHERE detail='preserve fixture'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected preserved legacy record: %d (%v)", count, err)
	}
}
