package postgres

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func seedRunningSteerAttempt(t *testing.T, s *Store) (domain.WorkflowPlan, domain.WorkflowRunReceipt, domain.WorkflowStartRequest, domain.DeviceSession, func(domain.WorkflowClaimScope) bool) {
	t.Helper()
	plan := approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	queued, claimReq := queueWorkflowClaim(t, s, plan, "z-root")
	device := pairWorkflowClaimDevice(t, s, "steer-worker")
	scope := domain.WorkflowClaimScope{
		ProjectID: workflowProject, Device: device.Device, Generation: device.Generation,
		Harness: claimReq.Harness, Role: "developer", Kind: "execute",
	}
	admit := func(actual domain.WorkflowClaimScope) bool { return actual == scope }
	if _, err := s.ClaimWorkflowRun(t.Context(), device.Ticket, workflowProject, claimReq, admit); err != nil {
		t.Fatal(err)
	}
	request := domain.WorkflowStartRequest{
		RunID: queued.RunID, Attempt: queued.Attempt, Revision: plan.Revision,
		Digest: plan.Digest, Harness: claimReq.Harness, BaseCommit: plan.Spec.BaseCommit,
	}
	if _, err := s.StartWorkflowExecute(t.Context(), device.Ticket, workflowProject, request, admit); err != nil {
		t.Fatal(err)
	}
	return plan, queued, request, device, admit
}

func TestRunSteerLifecycleAndWorkerReports(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	plan, run, request, device, admit := seedRunningSteerAttempt(t, s)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	if _, err := s.CreateRunSteer(ctx, "worker", workflowProject, run.RunID, run.Attempt,
		domain.SteerCreateRequest{Text: "denied"}, now); !errors.Is(err, domain.Denied) {
		t.Fatalf("worker create err = %v", err)
	}
	if _, err := s.CreateRunSteer(ctx, "owner", workflowProject, run.RunID, run.Attempt,
		domain.SteerCreateRequest{Text: "  "}, now); !errors.Is(err, domain.Invalid) {
		t.Fatalf("blank steer err = %v", err)
	}
	if _, err := s.CreateRunSteer(ctx, "owner", workflowProject, run.RunID, run.Attempt+1,
		domain.SteerCreateRequest{Text: "wrong attempt"}, now); !errors.Is(err, domain.Missing) {
		t.Fatalf("wrong attempt steer err = %v", err)
	}

	first, err := s.CreateRunSteer(ctx, "owner", workflowProject, run.RunID, run.Attempt,
		domain.SteerCreateRequest{Text: "fix the failing test"}, now)
	if err != nil || first.Status != domain.SteerStatusQueued || first.Actor != "owner" ||
		first.ProjectID != workflowProject || first.RunID != run.RunID || first.Attempt != run.Attempt ||
		first.IssueID != run.IssueID || first.FallbackReason != "" || first.DeliveredAt != nil {
		t.Fatalf("create queued steer = %+v err=%v", first, err)
	}
	second, err := s.CreateRunSteer(ctx, "main", workflowProject, run.RunID, run.Attempt,
		domain.SteerCreateRequest{Text: "also update docs"}, now.Add(time.Second))
	if err != nil || second.ID <= first.ID || second.Actor != "main" || second.Status != domain.SteerStatusQueued {
		t.Fatalf("second steer = %+v err=%v", second, err)
	}

	if _, err := s.ListRunSteers(ctx, "worker", workflowProject, run.RunID, run.Attempt); !errors.Is(err, domain.Denied) {
		t.Fatalf("worker list err = %v", err)
	}
	if _, err := s.ListRunSteers(ctx, "owner", otherWorkflowProject, run.RunID, run.Attempt); !errors.Is(err, domain.Missing) {
		t.Fatalf("cross-project list err = %v", err)
	}
	list, err := s.ListRunSteers(ctx, "owner", workflowProject, run.RunID, run.Attempt)
	if err != nil || len(list) != 2 || list[0].ID != first.ID || list[1].ID != second.ID {
		t.Fatalf("list steers = %+v err=%v", list, err)
	}

	other := pairWorkflowClaimDevice(t, s, "other-steer-worker")
	if _, err := s.PendingRunSteers(ctx, other.Ticket, workflowProject, request, admit); !errors.Is(err, domain.Denied) {
		t.Fatalf("other device pending err = %v", err)
	}
	if _, err := s.PendingRunSteers(ctx, device.Ticket, workflowProject, request, nil); !errors.Is(err, domain.Denied) {
		t.Fatalf("nil admission pending err = %v", err)
	}
	pending, err := s.PendingRunSteers(ctx, device.Ticket, workflowProject, request, admit)
	if err != nil || len(pending) != 2 || pending[0].ID != first.ID || pending[1].ID != second.ID {
		t.Fatalf("pending steers = %+v err=%v", pending, err)
	}

	writtenAt := now.Add(10 * time.Second)
	reported, err := s.ReportRunSteerState(ctx, device.Ticket, workflowProject, request, first.ID,
		domain.SteerStateRequest{Status: domain.SteerStatusWrittenToPTY}, writtenAt, admit)
	if err != nil || reported.Status != domain.SteerStatusWrittenToPTY || reported.DeliveredAt == nil ||
		!reported.DeliveredAt.Equal(writtenAt) {
		t.Fatalf("written report = %+v err=%v", reported, err)
	}
	if _, err := s.ReportRunSteerState(ctx, other.Ticket, workflowProject, request, first.ID,
		domain.SteerStateRequest{Status: domain.SteerStatusWrittenToPTY}, writtenAt, admit); !errors.Is(err, domain.Denied) {
		t.Fatalf("other device report err = %v", err)
	}
	replay, err := s.ReportRunSteerState(ctx, device.Ticket, workflowProject, request, first.ID,
		domain.SteerStateRequest{Status: domain.SteerStatusWrittenToPTY}, writtenAt.Add(time.Minute), admit)
	if err != nil || replay.DeliveredAt == nil || !replay.DeliveredAt.Equal(writtenAt) {
		t.Fatalf("idempotent written report = %+v err=%v", replay, err)
	}
	if _, err := s.ReportRunSteerState(ctx, device.Ticket, workflowProject, request, first.ID,
		domain.SteerStateRequest{Status: domain.SteerStatusDeliveryUnknown}, writtenAt, admit); !errors.Is(err, domain.WrongState) {
		t.Fatalf("written->unknown err = %v", err)
	}
	if _, err := s.ReportRunSteerState(ctx, device.Ticket, workflowProject, request, 999999,
		domain.SteerStateRequest{Status: domain.SteerStatusWrittenToPTY}, writtenAt, admit); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing steer report err = %v", err)
	}

	fallbackAt := now.Add(20 * time.Second)
	fallback, err := s.ReportRunSteerState(ctx, device.Ticket, workflowProject, request, second.ID,
		domain.SteerStateRequest{Status: domain.SteerStatusFallbackQueued, FallbackReason: domain.SteerFallbackAttached},
		fallbackAt, admit)
	if err != nil || fallback.Status != domain.SteerStatusFallbackQueued || fallback.FallbackReason != domain.SteerFallbackAttached || fallback.DeliveredAt != nil {
		t.Fatalf("attached fallback = %+v err=%v", fallback, err)
	}
	if _, err := s.ReportRunSteerState(ctx, device.Ticket, workflowProject, request, second.ID,
		domain.SteerStateRequest{Status: domain.SteerStatusFallbackQueued, FallbackReason: domain.SteerFallbackAgentBlocked},
		fallbackAt, admit); !errors.Is(err, domain.WrongState) {
		t.Fatalf("different fallback reason err = %v", err)
	}
	if _, err := s.ReportRunSteerState(ctx, device.Ticket, workflowProject, request, second.ID,
		domain.SteerStateRequest{Status: domain.SteerStatusWrittenToPTY}, fallbackAt, admit); !errors.Is(err, domain.WrongState) {
		t.Fatalf("fallback->written err = %v", err)
	}
	pending, err = s.PendingRunSteers(ctx, device.Ticket, workflowProject, request, admit)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after reports = %+v err=%v", pending, err)
	}

	// Server-side fail-open classification: blocked agent, unsafe terminal,
	// ended attempt. Each degraded steer is persisted as fallback_queued.
	workflowRunExec(t, s, `INSERT INTO bean_v2_run_status
		(run_id, attempt, agent_state, state_source, summary, attach_session, pty_rows, pty_cols)
		VALUES ($1,$2,'blocked','pty','waiting for approval','pty_1',24,80)`, run.RunID, run.Attempt)
	blocked, err := s.CreateRunSteer(ctx, "owner", workflowProject, run.RunID, run.Attempt,
		domain.SteerCreateRequest{Text: "blocked steer"}, now.Add(30*time.Second))
	if err != nil || blocked.Status != domain.SteerStatusFallbackQueued || blocked.FallbackReason != domain.SteerFallbackAgentBlocked {
		t.Fatalf("blocked fallback = %+v err=%v", blocked, err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_run_status SET agent_state='working', pty_rows=0, pty_cols=0 WHERE run_id=$1`, run.RunID)
	unsafeSteer, err := s.CreateRunSteer(ctx, "owner", workflowProject, run.RunID, run.Attempt,
		domain.SteerCreateRequest{Text: "unsafe steer"}, now.Add(31*time.Second))
	if err != nil || unsafeSteer.Status != domain.SteerStatusFallbackQueued || unsafeSteer.FallbackReason != domain.SteerFallbackUnsafe {
		t.Fatalf("unsafe terminal fallback = %+v err=%v", unsafeSteer, err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_run_status SET pty_rows=24, pty_cols=80 WHERE run_id=$1`, run.RunID)
	queued, err := s.CreateRunSteer(ctx, "owner", workflowProject, run.RunID, run.Attempt,
		domain.SteerCreateRequest{Text: "healthy steer"}, now.Add(32*time.Second))
	if err != nil || queued.Status != domain.SteerStatusQueued {
		t.Fatalf("healthy steer = %+v err=%v", queued, err)
	}
	workflowRunExec(t, s, `UPDATE bean_v2_runs SET status='completed' WHERE run_id=$1`, run.RunID)
	ended, err := s.CreateRunSteer(ctx, "owner", workflowProject, run.RunID, run.Attempt,
		domain.SteerCreateRequest{Text: "late steer"}, now.Add(33*time.Second))
	if err != nil || ended.Status != domain.SteerStatusFallbackQueued || ended.FallbackReason != domain.SteerFallbackRunEnded {
		t.Fatalf("ended run fallback = %+v err=%v", ended, err)
	}
	if plan.Revision < 1 || run.Attempt < 1 {
		t.Fatal("fixture lost scope")
	}
}

func TestRunSteerConcurrentCapAllowsOneOfFive(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	_, run, _, _, _ := seedRunningSteerAttempt(t, s)
	now := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)

	for i := 0; i < domain.MaxRunSteersPerAttempt-1; i++ {
		actor := "owner"
		if i%2 == 1 {
			actor = "main"
		}
		steer, err := s.CreateRunSteer(ctx, actor, workflowProject, run.RunID, run.Attempt,
			domain.SteerCreateRequest{Text: fmt.Sprintf("accepted-%02d", i)}, now.Add(time.Duration(i)*time.Second))
		if err != nil || steer.Status != domain.SteerStatusQueued {
			t.Fatalf("seed steer %d = %+v err=%v", i, steer, err)
		}
	}

	const concurrent = 5
	start := make(chan struct{})
	results := make(chan domain.RunSteer, concurrent)
	errs := make(chan error, concurrent)
	var wg sync.WaitGroup
	for i := 0; i < concurrent; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			actor := "owner"
			if i%2 == 1 {
				actor = "main"
			}
			steer, err := s.CreateRunSteer(ctx, actor, workflowProject, run.RunID, run.Attempt,
				domain.SteerCreateRequest{Text: fmt.Sprintf("concurrent-%d", i)}, now.Add(time.Minute))
			results <- steer
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent steer error: %v", err)
		}
	}
	queued, fallback := 0, 0
	for steer := range results {
		switch steer.Status {
		case domain.SteerStatusQueued:
			queued++
		case domain.SteerStatusFallbackQueued:
			if steer.FallbackReason != domain.SteerFallbackLimitReached {
				t.Fatalf("unexpected fallback reason: %+v", steer)
			}
			fallback++
		default:
			t.Fatalf("unexpected steer status: %+v", steer)
		}
	}
	if queued != 1 || fallback != 4 {
		t.Fatalf("concurrent 9+5 accepted=%d fallback=%d, want 1/4", queued, fallback)
	}
	list, err := s.ListRunSteers(ctx, "owner", workflowProject, run.RunID, run.Attempt)
	if err != nil || len(list) != domain.MaxRunSteersPerAttempt-1+concurrent {
		t.Fatalf("list after concurrency len=%d err=%v", len(list), err)
	}
	accepted, degraded := 0, 0
	for _, steer := range list {
		if steer.Status == domain.SteerStatusFallbackQueued {
			degraded++
		} else {
			accepted++
		}
	}
	if accepted != domain.MaxRunSteersPerAttempt || degraded != concurrent-1 {
		t.Fatalf("stored accepted=%d degraded=%d, want %d/%d", accepted, degraded, domain.MaxRunSteersPerAttempt, concurrent-1)
	}
}
