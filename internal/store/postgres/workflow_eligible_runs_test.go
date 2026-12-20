package postgres

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func eligibleWorkflowSelector(run domain.WorkflowRunReceipt) domain.WorkflowEligibleRun {
	return domain.WorkflowEligibleRun{
		ProjectID: run.ProjectID, PlanRevision: run.PlanRevision, PlanDigest: run.PlanDigest,
		IssueID: run.IssueID, IssueKey: run.IssueKey, RunID: run.RunID, Attempt: run.Attempt, Kind: run.Kind,
	}
}

func requireWorkflowEligibleRuns(t *testing.T, s *Store, ticket, project string, request domain.WorkflowEligibleRunsRequest,
	admit func(domain.WorkflowClaimScope) bool, want []domain.WorkflowEligibleRun, fault error) {
	t.Helper()
	got, err := s.ListWorkflowEligibleRuns(t.Context(), ticket, project, request, admit)
	if err != fault || !reflect.DeepEqual(got, want) {
		t.Fatalf("eligible Runs = %+v, %v; want %+v, %v", got, err, want, fault)
	}
}

func TestWorkflowEligibleRunsFiltersProjectAndRoleBeforeLimit(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	spec := workflowPlanFixture()
	spec.Issues = nil
	for _, key := range []string{"developer-first", "developer-tie", "writer-early", "writer-next", "pending", "claimed", "assigned", "obsolete", "dependent", "upstream"} {
		role := "developer"
		if strings.HasPrefix(key, "writer-") {
			role = "writer"
		}
		issue := domain.WorkflowIssueSpec{IssueKey: key, Title: key, Role: role, WritePaths: []string{key + "/private-source.txt"}}
		if key == "dependent" {
			issue.DependsOn = []string{"upstream"}
		}
		spec.Issues = append(spec.Issues, issue)
	}
	approved := func(project string) domain.WorkflowPlan {
		t.Helper()
		return approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, project, spec))
	}
	superseded := approved(workflowProject)
	old, _ := queueWorkflowClaim(t, s, superseded, "developer-first")
	plan := approved(workflowProject)
	otherPlan := approved(otherWorkflowProject)
	foreign, _ := queueWorkflowClaim(t, s, otherPlan, "developer-first")
	first, _ := queueWorkflowClaim(t, s, plan, "developer-first")
	tie, _ := queueWorkflowClaim(t, s, plan, "developer-tie")
	writer, _ := queueWorkflowClaim(t, s, plan, "writer-early")
	writerNext, _ := queueWorkflowClaim(t, s, plan, "writer-next")
	pending, _ := queueWorkflowClaim(t, s, plan, "pending")
	claimed, claim := queueWorkflowClaim(t, s, plan, "claimed")
	assigned, _ := queueWorkflowClaim(t, s, plan, "assigned")
	obsolete, _ := queueWorkflowClaim(t, s, plan, "obsolete")
	signed := seedWorkflowRunDelivery(t, s, plan, "upstream", "eligible-upstream-pin", 1, true)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='ready' WHERE project_id=$1 AND plan_revision=$2 AND issue_key='dependent'`,
		plan.ProjectID, plan.Revision)
	dependent, _ := queueWorkflowClaim(t, s, plan, "dependent")
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_at=NULL,accepted_by=NULL WHERE delivery_id=$1`, signed.DeliveryID)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='pending' WHERE issue_id=$1`, pending.IssueID)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET harness='already-assigned' WHERE run_id=$1`, assigned.RunID)
	workflowRunExec(t, s, `INSERT INTO bean_v2_runs (run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,status)
		VALUES ($1,$2,2,'execute','newer-fixture',repeat('a',64),'needs_check')`, "run_"+strings.Repeat("9", 64), obsolete.IssueID)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET created_at=statement_timestamp()-interval '2 minutes'
		WHERE run_id=ANY($1::text[])`, []string{old.RunID, foreign.RunID, writer.RunID, writerNext.RunID, pending.RunID, claimed.RunID, assigned.RunID, obsolete.RunID, dependent.RunID})
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET created_at=statement_timestamp()-interval '1 minute'
		WHERE run_id IN ($1,$2)`, first.RunID, tie.RunID)

	device := pairWorkflowClaimDevice(t, s, "eligible-worker")
	if _, err := s.ClaimWorkflowRun(ctx, device.Ticket, plan.ProjectID, claim, func(domain.WorkflowClaimScope) bool { return true }); err != nil {
		t.Fatal(err)
	}
	request := domain.WorkflowEligibleRunsRequest{Harness: "codex", Role: "developer", Kind: "execute", Limit: 1}
	scope := domain.WorkflowClaimScope{ProjectID: workflowProject, Device: device.Device, Generation: device.Generation,
		Harness: request.Harness, Role: request.Role, Kind: request.Kind}
	admit := func(got domain.WorkflowClaimScope) bool { return got == scope }
	want := []domain.WorkflowEligibleRun{eligibleWorkflowSelector(first), eligibleWorkflowSelector(tie)}
	slices.SortFunc(want, func(a, b domain.WorkflowEligibleRun) int { return strings.Compare(a.RunID, b.RunID) })
	requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, request, admit, want[:1], nil)
	request.Limit = domain.MaxWorkflowEligibleRuns
	requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, request, admit, want, nil)
	requireWorkflowEligibleRuns(t, s, device.Ticket, otherWorkflowProject, request, admit, nil, domain.Denied)
	wrongHarness := request
	wrongHarness.Harness = "another-valid-harness"
	requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, wrongHarness, admit, nil, domain.Denied)
	if calls := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs WHERE run_id=ANY($1::text[])
		AND status='queued' AND worker_device IS NULL AND harness IS NULL AND last_heartbeat_at IS NULL`, []string{first.RunID, tie.RunID}); calls != 2 {
		t.Fatalf("discovery changed an execute assignment: %d untouched", calls)
	}
	encoded, err := json.Marshal(want)
	if err != nil || strings.Contains(string(encoded), "private-source.txt") || strings.Contains(string(encoded), spec.BaseCommit) ||
		strings.Contains(string(encoded), device.Device) || strings.Contains(string(encoded), device.Ticket) {
		t.Fatal("discovery returned execution inputs or device credentials")
	}

	writerRequest := request
	writerRequest.Role = "writer"
	writerScope := scope
	writerScope.Role = writerRequest.Role
	writerWant := []domain.WorkflowEligibleRun{eligibleWorkflowSelector(writer), eligibleWorkflowSelector(writerNext)}
	slices.SortFunc(writerWant, func(a, b domain.WorkflowEligibleRun) int { return strings.Compare(a.RunID, b.RunID) })
	requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, writerRequest,
		func(got domain.WorkflowClaimScope) bool { return got == writerScope }, writerWant, nil)
	foreignScope := scope
	foreignScope.ProjectID = otherWorkflowProject
	requireWorkflowEligibleRuns(t, s, device.Ticket, otherWorkflowProject, request,
		func(got domain.WorkflowClaimScope) bool { return got == foreignScope }, []domain.WorkflowEligibleRun{eligibleWorkflowSelector(foreign)}, nil)
	upperRole := request
	upperRole.Role = "Developer"
	requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, upperRole, func(domain.WorkflowClaimScope) bool { return true },
		[]domain.WorkflowEligibleRun{}, nil)

	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET accepted_at=statement_timestamp(),accepted_by='owner' WHERE delivery_id=$1`, signed.DeliveryID)
	request.Limit = 1
	requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, request, admit,
		[]domain.WorkflowEligibleRun{eligibleWorkflowSelector(dependent)}, nil)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET write_paths=ARRAY['changed'] WHERE issue_id=$1`, dependent.IssueID)
	requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, request, admit, want[:1], nil)
	selected := want[0]
	if _, err := s.ClaimWorkflowRun(ctx, device.Ticket, selected.ProjectID, domain.WorkflowClaimRequest{
		RunID: selected.RunID, Revision: selected.PlanRevision, Digest: selected.PlanDigest, Harness: request.Harness,
	}, admit); err != nil {
		t.Fatalf("canonical listed execute failed claim: %v", err)
	}
	requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, request, admit, want[1:], nil)
}

func TestWorkflowEligibleRunsSkipsAttemptHistory(t *testing.T) {
	s := newWorkflowPlanStore(t)
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	other := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, otherWorkflowProject, workflowPlanFixture()))
	target, _ := queueWorkflowClaim(t, s, plan, "z-root")
	foreign, _ := queueWorkflowClaim(t, s, other, "z-root")
	device := pairWorkflowClaimDevice(t, s, "eligible-history")
	request := domain.WorkflowEligibleRunsRequest{Harness: "codex", Role: "developer", Kind: "execute", Limit: 1}
	allow := func(domain.WorkflowClaimScope) bool { return true }

	// Keep one queued Run per project. Add synthetic terminal attempts first
	// to the other project, then to the selected Issue itself.
	for _, run := range []*domain.WorkflowRunReceipt{&foreign, &target} {
		run.Attempt = 10001
		workflowRunExec(t, s, `UPDATE bean_v2_runs SET attempt=$2 WHERE run_id=$1`, run.RunID, run.Attempt)
		workflowRunExec(t, s, `INSERT INTO bean_v2_runs
			(run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,status,worker_device,harness,last_heartbeat_at)
			SELECT 'run_'||encode(sha256(convert_to($1||':'||n::text,'UTF8')),'hex'),$1,n,'execute','old-'||n::text,
				repeat('a',64),'completed','retired:'||repeat('b',64),'codex',now()
			FROM generate_series(1,$2::int-1) n`, run.IssueID, run.Attempt)
		workflowRunExec(t, s, `ANALYZE bean_v2_runs, bean_v2_issues, bean_v2_plans`)
		requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, request, allow,
			[]domain.WorkflowEligibleRun{eligibleWorkflowSelector(target)}, nil)

		// Compare work to a single heap scan without pinning a particular
		// planner node, cache state, or execution time.
		var report []struct {
			Plan struct {
				Hits  int `json:"Shared Hit Blocks"`
				Reads int `json:"Shared Read Blocks"`
			}
		}
		err := s.Pool.QueryRow(t.Context(), `EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, FORMAT JSON) `+eligibleWorkflowRunsQuery,
			workflowProject, plan.Revision, plan.Digest, request.Kind, request.Role, device.Device, request.Limit).Scan(&report)
		if err != nil || len(report) != 1 {
			t.Fatalf("explain eligible Runs: %+v, %v", report, err)
		}
		blocks := report[0].Plan.Hits + report[0].Plan.Reads
		pages := workflowPlanCount(t, s, `SELECT pg_relation_size('bean_v2_runs') / current_setting('block_size')::bigint`)
		t.Logf("history added to %s: query shared blocks=%d, Runs heap pages=%d", run.ProjectID, blocks, pages)
		if blocks == 0 || blocks >= pages {
			t.Errorf("expected discovery to access fewer blocks than a full scan of Run history")
		}
	}
}

func TestWorkflowEligibleRunsNewerExecuteHidesQueuedReview(t *testing.T) {
	s := newWorkflowPlanStore(t)
	fixture := seedWorkflowReviewClaim(t, s)
	worker := pairWorkflowClaimDevice(t, s, "eligible-reviewer")
	request := domain.WorkflowEligibleRunsRequest{Harness: fixture.request.Harness, Role: fixture.plan.Spec.Reviewer, Kind: "review", Limit: 1}
	allow := func(domain.WorkflowClaimScope) bool { return true }
	listed, err := s.ListWorkflowEligibleRuns(t.Context(), worker.Ticket, workflowProject, request, allow)
	if err != nil || len(listed) != 1 || listed[0].RunID != fixture.review.RunID {
		t.Fatalf("expected queued review before newer attempt: %+v, %v", listed, err)
	}
	// Attempt order is shared by both kinds and independent of creation time.
	workflowRunExec(t, s, `INSERT INTO bean_v2_runs
		(run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,status,created_at)
		VALUES ('run_'||repeat('9',64),$1,$2,'execute','newer-execute',repeat('a',64),'failed',now()-interval '1 hour')`,
		fixture.review.IssueID, fixture.review.Attempt+1)
	requireWorkflowEligibleRuns(t, s, worker.Ticket, workflowProject, request, allow, []domain.WorkflowEligibleRun{}, nil)
}

func TestWorkflowEligibleRunsReviewMatchesCurrentIndependentTarget(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	fixture := seedWorkflowReviewClaim(t, s)
	worker := pairWorkflowClaimDevice(t, s, "eligible-reviewer")
	project := fixture.plan.ProjectID
	allow := func(domain.WorkflowClaimScope) bool { return true }
	request := domain.WorkflowEligibleRunsRequest{Harness: fixture.request.Harness, Role: fixture.plan.Spec.Reviewer, Kind: "review", Limit: 1}
	scope := domain.WorkflowClaimScope{ProjectID: project, Device: worker.Device, Generation: worker.Generation,
		Harness: request.Harness, Role: request.Role, Kind: request.Kind}
	admit := func(got domain.WorkflowClaimScope) bool { return got == scope }
	want := eligibleWorkflowSelector(fixture.review.WorkflowRunReceipt)
	want.TargetDeliveryID, want.TargetDeliveryDigest = fixture.request.DeliveryID, fixture.request.DeliveryDigest
	want.TargetRunID, want.TargetAttempt = fixture.execution.RunID, fixture.execution.Attempt

	// An earlier review of the listing Device's own execution must not consume
	// the one-slot discovery window. Start is synthetic in this Store fixture.
	own, claim := queueWorkflowClaim(t, s, fixture.plan, "a-display")
	if _, err := s.ClaimWorkflowRun(ctx, worker.Ticket, project, claim, allow); err != nil {
		t.Fatal(err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='running' WHERE run_id=$1`, own.RunID)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='running' WHERE issue_id=$1`, own.IssueID)
	completed, err := s.CompleteWorkflowExecute(ctx, worker.Ticket, domain.WorkflowExecuteCompletion{
		ProjectID: project, PlanRevision: own.PlanRevision, PlanDigest: own.PlanDigest, IssueID: own.IssueID,
		RunID: own.RunID, Attempt: own.Attempt, CompletionKey: "own-execution",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{PatchText: "fixture patch", Summary: "fixture", Checks: []domain.WorkflowCheckResult{}},
	}, func(string, []string, string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	ownReview, err := s.DelegateWorkflowReview(ctx, "owner", project, domain.WorkflowReviewRequest{
		WorkflowRunRequest: workflowRunRequest(fixture.plan, own.IssueKey, "review-own-execution"),
		DeliveryID:         completed.DeliveryID, DeliveryDigest: completed.DeliveryDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET created_at=statement_timestamp()-interval '1 hour' WHERE run_id=$1`, ownReview.RunID)

	none := []domain.WorkflowEligibleRun{}
	requireWorkflowEligibleRuns(t, s, worker.Ticket, project, request, admit, []domain.WorkflowEligibleRun{want}, nil)
	executorRole := request
	executorRole.Role = "developer"
	requireWorkflowEligibleRuns(t, s, worker.Ticket, project, executorRole, allow, none, nil)

	workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=NULL WHERE issue_id=$1`, want.IssueID)
	requireWorkflowEligibleRuns(t, s, worker.Ticket, project, request, admit, none, nil)
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=$2 WHERE issue_id=$1`, want.IssueID, want.TargetDeliveryID)
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET review_verdict='approved' WHERE delivery_id=$1`, want.TargetDeliveryID)
	requireWorkflowEligibleRuns(t, s, worker.Ticket, project, request, admit, none, nil)
	workflowRunExec(t, s, `UPDATE bean_v2_deliveries SET review_verdict=NULL WHERE delivery_id=$1`, want.TargetDeliveryID)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='failed' WHERE run_id=$1`, want.TargetRunID)
	requireWorkflowEligibleRuns(t, s, worker.Ticket, project, request, admit, none, nil)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='completed' WHERE run_id=$1`, want.TargetRunID)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json='[]' WHERE run_id=$1`, want.RunID)
	requireWorkflowEligibleRuns(t, s, worker.Ticket, project, request, admit, none, nil)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET upstream_deliveries_json=$2 WHERE run_id=$1`, want.RunID, fixture.execution.UpstreamDeliveries)
	requireWorkflowEligibleRuns(t, s, worker.Ticket, project, request, admit, []domain.WorkflowEligibleRun{want}, nil)

	if err := s.RevokeDevice(ctx, "owner", fixture.executor.Device, fixture.executor.Generation); err != nil {
		t.Fatal(err)
	}
	replacement := pairWorkflowClaimDevice(t, s, fixture.executor.Device)
	otherWant := eligibleWorkflowSelector(ownReview.WorkflowRunReceipt)
	otherWant.TargetDeliveryID, otherWant.TargetDeliveryDigest = completed.DeliveryID, completed.DeliveryDigest
	otherWant.TargetRunID, otherWant.TargetAttempt = own.RunID, own.Attempt
	requireWorkflowEligibleRuns(t, s, replacement.Ticket, project, request, allow, []domain.WorkflowEligibleRun{otherWant}, nil)
	var state string
	if err := s.Pool.QueryRow(ctx, `SELECT status FROM bean_v2_runs WHERE run_id=$1 AND worker_device IS NULL AND harness IS NULL`, want.RunID).Scan(&state); err != nil || state != "queued" {
		t.Fatalf("discovery changed the review Run: %q (%v)", state, err)
	}
	if _, err := s.ClaimWorkflowReview(ctx, worker.Ticket, project, fixture.request, admit); err != nil {
		t.Fatalf("canonical listed review failed claim: %v", err)
	}
	requireWorkflowEligibleRuns(t, s, worker.Ticket, project, request, admit, none, nil)
}

func TestWorkflowEligibleRunsValidatesAdmissionAndFencesRevocation(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	device := pairWorkflowClaimDevice(t, s, "eligible-revoked-worker")
	request := domain.WorkflowEligibleRunsRequest{Harness: "codex", Role: "developer", Kind: "execute", Limit: 2}
	allow := func(domain.WorkflowClaimScope) bool { return true }
	requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, request, nil, nil, domain.Denied)
	requireWorkflowEligibleRuns(t, s, "owner", workflowProject, request, allow, nil, domain.InvalidDeviceTicket)
	requireWorkflowEligibleRuns(t, s, device.Generation, workflowProject, request, allow, nil, domain.InvalidDeviceTicket)
	for _, bad := range []domain.WorkflowEligibleRunsRequest{
		{Harness: "../x", Role: "developer", Kind: "execute", Limit: 1},
		{Harness: "codex", Role: "", Kind: "execute", Limit: 1},
		{Harness: "codex", Role: "developer", Kind: "other", Limit: 1},
		{Harness: "codex", Role: "developer", Kind: "execute", Limit: 0},
		{Harness: "codex", Role: "developer", Kind: "execute", Limit: domain.MaxWorkflowEligibleRuns + 1},
	} {
		requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, bad, allow, nil, domain.Invalid)
	}
	requireWorkflowEligibleRuns(t, s, device.Ticket, "missing_project", request, func(domain.WorkflowClaimScope) bool { return false }, nil, domain.Denied)
	requireWorkflowEligibleRuns(t, s, device.Ticket, "missing_project", request, allow, nil, domain.Missing)
	requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, request, allow, []domain.WorkflowEligibleRun{}, nil)

	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	run, _ := queueWorkflowClaim(t, s, plan, "z-root")
	scope := domain.WorkflowClaimScope{ProjectID: workflowProject, Device: device.Device, Generation: device.Generation,
		Harness: request.Harness, Role: request.Role, Kind: request.Kind}
	admit := func(got domain.WorkflowClaimScope) bool { return got == scope }
	want := []domain.WorkflowEligibleRun{eligibleWorkflowSelector(run)}
	requireWorkflowEligibleRuns(t, s, device.Ticket, workflowProject, request, admit, want, nil)

	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if err := lockDeviceLedger(ctx, holder); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `UPDATE bean_devices SET revoked_at=statement_timestamp() WHERE hash=$1`, domain.Hash([]byte(device.Ticket))); err != nil {
		t.Fatal(err)
	}
	type discovery struct {
		runs []domain.WorkflowEligibleRun
		err  error
	}
	result := make(chan discovery, 1)
	go func() {
		runs, err := s.ListWorkflowEligibleRuns(ctx, device.Ticket, workflowProject, request, admit)
		result <- discovery{runs, err}
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var waiting bool
		if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE $1=ANY(pg_blocking_pids(pid)) AND query='SELECT latest FROM bean_v2_thread WHERE id=''main'' FOR UPDATE')`,
			holder.Conn().PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case premature := <-result:
			t.Fatalf("discovery escaped revocation fence: %+v", premature)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-result; got.err != domain.InvalidDeviceTicket || got.runs != nil {
		t.Fatalf("revoked concurrent discovery: %+v", got)
	}
	replacement := pairWorkflowClaimDevice(t, s, device.Device)
	requireWorkflowEligibleRuns(t, s, replacement.Ticket, workflowProject, request, admit, nil, domain.Denied)
	scope.Generation = replacement.Generation
	requireWorkflowEligibleRuns(t, s, replacement.Ticket, workflowProject, request, admit, want, nil)
}
