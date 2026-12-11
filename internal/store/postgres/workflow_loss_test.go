package postgres

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func workflowLossTestSpec(keys ...string) domain.WorkflowPlanSpec {
	spec := workflowPlanFixture()
	spec.Issues = make([]domain.WorkflowIssueSpec, 0, len(keys))
	for _, key := range keys {
		spec.Issues = append(spec.Issues, domain.WorkflowIssueSpec{IssueKey: key, Title: key, Role: "developer"})
	}
	return spec
}

func seedWorkflowLossRun(t *testing.T, s *Store, plan domain.WorkflowPlan, issue, runState, issueState string, heartbeat *time.Time) domain.WorkflowRunReceipt {
	t.Helper()
	run, err := s.DelegateWorkflowRun(t.Context(), "owner", plan.ProjectID, workflowRunRequest(plan, issue, "scan-"+issue))
	if err != nil {
		t.Fatal(err)
	}
	// Claim, admission and heartbeat are synthetic in this Store fixture.
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status=$2,last_heartbeat_at=$3,worker_device=$4,harness='fixture-linux'
		WHERE run_id=$1`, run.RunID, runState, heartbeat, "fixture-worker:"+strings.Repeat("a", 64))
	workflowRunExec(t, s, `UPDATE bean_v2_issues SET status=$2 WHERE issue_id=$1`, run.IssueID, issueState)
	return run
}

func requireWorkflowLossStates(t *testing.T, s *Store, runID, wantRun, wantIssue string) {
	t.Helper()
	var run, issue string
	if err := s.Pool.QueryRow(t.Context(), `SELECT r.status,i.status FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
		WHERE r.run_id=$1`, runID).Scan(&run, &issue); err != nil || run != wantRun || issue != wantIssue {
		t.Fatalf("Run %s states %s/%s (%v), want %s/%s", runID, run, issue, err, wantRun, wantIssue)
	}
}

func requireWorkflowLossAttempt(t *testing.T, got WorkflowLostAttempt, run domain.WorkflowRunReceipt, heartbeat time.Time) {
	t.Helper()
	want := WorkflowLostAttempt{
		ProjectID: run.ProjectID, PlanRevision: run.PlanRevision, PlanDigest: run.PlanDigest, IssueID: run.IssueID,
		RunID: run.RunID, Attempt: run.Attempt, Kind: run.Kind, LastHeartbeatAt: heartbeat.UTC(),
	}
	if got != want {
		t.Fatalf("lost attempt %+v, want %+v", got, want)
	}
}

func TestWorkflowLossScanBoundsAndSkips(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	var now time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	oldest, later := now.Add(-40*time.Minute), now.Add(-20*time.Minute)
	spec := workflowLossTestSpec("tie-one", "tie-two", "later", "fresh", "claimed", "no-heartbeat", "newer-attempt", "wrong-issue-state", "no-worker")
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	ties := []domain.WorkflowRunReceipt{
		seedWorkflowLossRun(t, s, plan, "tie-one", "running", "running", &oldest),
		seedWorkflowLossRun(t, s, plan, "tie-two", "running", "running", &oldest),
	}
	slices.SortFunc(ties, func(a, b domain.WorkflowRunReceipt) int { return strings.Compare(a.RunID, b.RunID) })
	last := seedWorkflowLossRun(t, s, plan, "later", "running", "running", &later)
	fresh := seedWorkflowLossRun(t, s, plan, "fresh", "running", "running", &now)
	claimed := seedWorkflowLossRun(t, s, plan, "claimed", "claimed", "ready", &oldest)
	noHeartbeat := seedWorkflowLossRun(t, s, plan, "no-heartbeat", "running", "running", nil)
	oldAttempt := seedWorkflowLossRun(t, s, plan, "newer-attempt", "running", "running", &oldest)
	changed := seedWorkflowLossRun(t, s, plan, "wrong-issue-state", "running", "awaiting_accept", &oldest)
	noWorker := seedWorkflowLossRun(t, s, plan, "no-worker", "running", "running", &oldest)
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET worker_device=NULL WHERE run_id=$1`, noWorker.RunID)
	workflowRunExec(t, s, `INSERT INTO bean_v2_runs(run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,status)
		VALUES ('scan-replacement-fixture',$1,$2,'execute','scan-replacement',repeat('a',64),'queued')`, oldAttempt.IssueID, oldAttempt.Attempt+1)

	archivedSpec := workflowLossTestSpec("archived")
	archivedPlan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, otherWorkflowProject, archivedSpec))
	archived := seedWorkflowLossRun(t, s, archivedPlan, "archived", "running", "running", &oldest)
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, otherWorkflowProject, archivedSpec))

	const grace = 5 * time.Minute
	for _, invalid := range []struct {
		grace time.Duration
		limit int
	}{{0, 1}, {-time.Second, 1}, {grace, 0}, {grace, MaxWorkflowLossScanBatch + 1}} {
		if lost, err := s.ScanWorkflowLoss(ctx, invalid.grace, invalid.limit); err != domain.Invalid || len(lost) != 0 {
			t.Fatalf("invalid sweep (%v,%d): %+v (%v)", invalid.grace, invalid.limit, lost, err)
		}
	}
	first, err := s.ScanWorkflowLoss(ctx, grace, 1)
	if err != nil || len(first) != 1 {
		t.Fatalf("first sweep: %+v (%v)", first, err)
	}
	requireWorkflowLossAttempt(t, first[0], ties[0], oldest)
	requireWorkflowLossStates(t, s, ties[0].RunID, "needs_check", "needs_check")
	requireWorkflowLossStates(t, s, ties[1].RunID, "running", "running")

	rest, err := s.ScanWorkflowLoss(ctx, grace, MaxWorkflowLossScanBatch)
	if err != nil || len(rest) != 2 {
		t.Fatalf("remaining sweep: %+v (%v)", rest, err)
	}
	requireWorkflowLossAttempt(t, rest[0], ties[1], oldest)
	requireWorkflowLossAttempt(t, rest[1], last, later)
	requireWorkflowLossStates(t, s, ties[1].RunID, "needs_check", "needs_check")
	requireWorkflowLossStates(t, s, last.RunID, "needs_check", "needs_check")
	for _, run := range []domain.WorkflowRunReceipt{fresh, noHeartbeat, oldAttempt, noWorker, archived} {
		requireWorkflowLossStates(t, s, run.RunID, "running", "running")
	}
	requireWorkflowLossStates(t, s, changed.RunID, "running", "awaiting_accept")
	requireWorkflowLossStates(t, s, claimed.RunID, "claimed", "ready")
	requireWorkflowLossStates(t, s, "scan-replacement-fixture", "queued", "running")
	if repeat, err := s.ScanWorkflowLoss(ctx, grace, MaxWorkflowLossScanBatch); err != nil || len(repeat) != 0 {
		t.Fatalf("empty rescan: %+v (%v)", repeat, err)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_runs`); count != len(spec.Issues)+2 {
		t.Fatalf("scan changed attempt count to %d", count)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_runs`); count != 0 {
		t.Fatalf("scan changed %d legacy Runs", count)
	}
}

func TestWorkflowLossScanRechecksAfterProjectLock(t *testing.T) {
	for _, tc := range []struct {
		name, update string
	}{
		{"renewed heartbeat", `UPDATE bean_v2_runs SET last_heartbeat_at=statement_timestamp() WHERE run_id=$1`},
		{"changed lifecycle", `UPDATE bean_v2_runs SET worker_device='replacement:'||repeat('b',64) WHERE run_id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newWorkflowPlanStore(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			spec := workflowLossTestSpec("locked")
			plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
			var expired time.Time
			if err := s.Pool.QueryRow(ctx, `SELECT statement_timestamp()-interval '1 hour'`).Scan(&expired); err != nil {
				t.Fatal(err)
			}
			run := seedWorkflowLossRun(t, s, plan, "locked", "running", "running", &expired)
			holder, err := s.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if err := lockWorkflowProject(ctx, holder, run.ProjectID); err != nil {
				t.Fatal(err)
			}
			type scanResult struct {
				lost []WorkflowLostAttempt
				err  error
			}
			result := make(chan scanResult, 1)
			go func() {
				lost, err := s.ScanWorkflowLoss(ctx, time.Minute, 1)
				result <- scanResult{lost, err}
			}()
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				var waiting bool
				if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
					WHERE $1=ANY(pg_blocking_pids(pid)) AND query='SELECT project_id FROM bean_projects WHERE project_id=$1 FOR UPDATE')`,
					holder.Conn().PgConn().PID()).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case got := <-result:
					t.Fatalf("scan did not wait for the project lock: %+v (%v)", got.lost, got.err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-tick.C:
				}
			}
			if _, err := holder.Exec(ctx, tc.update, run.RunID); err != nil {
				t.Fatal(err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			got := <-result
			if got.err != nil || len(got.lost) != 0 {
				t.Fatalf("scan changed an attempt after %s: %+v (%v)", tc.name, got.lost, got.err)
			}
			requireWorkflowLossStates(t, s, run.RunID, "running", "running")
		})
	}
}

func TestWorkflowLossScanRollsBackBothStatesOnWriteFailure(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	var expired time.Time
	if err := s.Pool.QueryRow(ctx, `SELECT statement_timestamp()-interval '1 hour'`).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	firstHeartbeat := expired.Add(-time.Minute)
	spec := workflowLossTestSpec("first", "reject")
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, spec))
	first := seedWorkflowLossRun(t, s, plan, "first", "running", "running", &firstHeartbeat)
	reject := seedWorkflowLossRun(t, s, plan, "reject", "running", "running", &expired)
	workflowRunExec(t, s, `ALTER TABLE bean_v2_issues ADD CHECK(issue_key<>'reject' OR status<>'needs_check')`)
	lost, err := s.ScanWorkflowLoss(ctx, time.Minute, 2)
	if err == nil || len(lost) != 1 {
		t.Fatalf("partially successful sweep: %+v (%v)", lost, err)
	}
	requireWorkflowLossAttempt(t, lost[0], first, firstHeartbeat)
	requireWorkflowLossStates(t, s, first.RunID, "needs_check", "needs_check")
	requireWorkflowLossStates(t, s, reject.RunID, "running", "running")
}

func TestWorkflowLossScanPreservesLateEvidence(t *testing.T) {
	t.Run("execute", func(t *testing.T) {
		s := newWorkflowPlanStore(t)
		ctx := t.Context()
		request, worker := seedWorkflowCompletion(t, s, workflowPlanFixture())
		workflowRunExec(t, s, `UPDATE bean_v2_runs SET last_heartbeat_at=statement_timestamp()-interval '1 hour' WHERE run_id=$1`, request.RunID)
		lost, err := s.ScanWorkflowLoss(ctx, time.Minute, 1)
		if err != nil || len(lost) != 1 || lost[0].RunID != request.RunID || lost[0].Kind != "execute" {
			t.Fatalf("execute loss: %+v (%v)", lost, err)
		}
		validate := func(string, []string, string) error { return nil }
		receipt, err := s.CompleteWorkflowExecute(ctx, worker.Ticket, request, validate)
		if err != nil {
			t.Fatal(err)
		}
		replay, err := s.CompleteWorkflowExecute(ctx, worker.Ticket, request, validate)
		if err != nil || replay != receipt {
			t.Fatalf("late execute replay %+v (%v)", replay, err)
		}
		delivery, err := s.WorkflowDelivery(ctx, "owner", request.ProjectID, receipt.DeliveryID)
		if err != nil || delivery.Current || delivery.RunID != request.RunID || delivery.Attempt != request.Attempt ||
			delivery.PatchText != request.PatchText || delivery.DeliveryDigest != receipt.DeliveryDigest {
			t.Fatalf("late execute delivery: %+v (%v)", delivery, err)
		}
		var note string
		if err := s.Pool.QueryRow(ctx, `SELECT body FROM bean_v2_work_notes WHERE note_id=$1 AND run_id=$2`,
			receipt.WorkNoteID, request.RunID).Scan(&note); err != nil || note != request.WorkNote {
			t.Fatalf("late work note %q (%v)", note, err)
		}
		requireWorkflowLossStates(t, s, request.RunID, "needs_check", "needs_check")
	})
	t.Run("review", func(t *testing.T) {
		s := newWorkflowPlanStore(t)
		ctx := t.Context()
		request, _, reviewer := seedReviewCompletion(t, s)
		workflowRunExec(t, s, `UPDATE bean_v2_runs SET attempt=3,last_heartbeat_at=statement_timestamp()-interval '1 hour' WHERE run_id=$1`, request.RunID)
		request.Attempt = 3
		replaced := seedWorkflowRunDelivery(t, s, domain.WorkflowPlan{ProjectID: request.ProjectID, Revision: request.PlanRevision},
			"z-root", "changed-review-candidate", 2, false)
		workflowRunExec(t, s, `UPDATE bean_v2_issues SET status='in_review' WHERE issue_id=$1`, request.IssueID)
		if lost, err := s.ScanWorkflowLoss(ctx, time.Minute, 1); err != nil || len(lost) != 0 {
			t.Fatalf("review targeting replaced Delivery %s: %+v (%v)", replaced.DeliveryID, lost, err)
		}
		requireWorkflowLossStates(t, s, request.RunID, "running", "in_review")
		workflowRunExec(t, s, `UPDATE bean_v2_issues SET current_delivery_id=$2 WHERE issue_id=$1`, request.IssueID, request.DeliveryID)
		lost, err := s.ScanWorkflowLoss(ctx, time.Minute, 1)
		if err != nil || len(lost) != 1 || lost[0].RunID != request.RunID || lost[0].Kind != "review" {
			t.Fatalf("review loss: %+v (%v)", lost, err)
		}
		receipt, err := s.CompleteWorkflowReview(ctx, reviewer.Ticket, request)
		if err != nil || !receipt.Archived || receipt.DeliveryID != request.DeliveryID || receipt.DeliveryDigest != request.DeliveryDigest {
			t.Fatalf("late review receipt %+v (%v)", receipt, err)
		}
		replay, err := s.CompleteWorkflowReview(ctx, reviewer.Ticket, request)
		if err != nil || replay != receipt {
			t.Fatalf("late review replay %+v (%v)", replay, err)
		}
		var current string
		var verdict *string
		if err := s.Pool.QueryRow(ctx, `SELECT i.current_delivery_id,d.review_verdict
			FROM bean_v2_issues i JOIN bean_v2_deliveries d ON d.issue_id=i.issue_id AND d.delivery_id=i.current_delivery_id
			WHERE i.issue_id=$1`, request.IssueID).Scan(&current, &verdict); err != nil || current != request.DeliveryID || verdict != nil {
			t.Fatalf("late review mutated current candidate %q, verdict %v (%v)", current, verdict, err)
		}
		requireWorkflowLossStates(t, s, request.RunID, "needs_check", "needs_check")
	})
}
