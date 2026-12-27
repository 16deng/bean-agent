package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRunSteerHTTPLifecycle(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	const projectID = "project-steer-http"
	const base = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	ownerServer := client.Client{Addr: f.addr, Token: f.owner}
	if _, err := ownerServer.RegisterProject(ctx, domain.ProjectRegistration{
		ProjectID: projectID, Name: "steer http", InitialCommit: base,
	}); err != nil {
		t.Fatal(err)
	}
	plan, err := ownerServer.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Steer an active run", BaseCommit: base, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{{
			IssueKey: "root", Title: "Root task", Role: "developer",
			WritePaths: []string{"src/a.go"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ownerServer.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
		t.Fatal(err)
	}
	run, err := ownerServer.DelegateWorkflowRun(ctx, projectID, domain.WorkflowRunRequest{
		Revision: plan.Revision, Digest: plan.Digest, IssueKey: "root", IdempotencyKey: "steer-run",
	})
	if err != nil {
		t.Fatal(err)
	}

	pool, err := pgxpool.New(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := &postgres.Store{Pool: pool}
	harness := "fixture-harness"
	code, err := store.PairCode(ctx, "owner", "steer-http-worker", 300)
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := client.NewPairing("http://" + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	deviceSession, err := pairing.Redeem(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.WorkflowClaimScope{
		ProjectID: projectID, Device: deviceSession.Device, Generation: deviceSession.Generation,
		Harness: harness, Role: "developer", Kind: "execute",
	}
	handler, err := control.NewWithWorkflowAdmission(store, f.owner, f.main, strings.Repeat("l", 40), nil,
		func(actual domain.WorkflowClaimScope) bool { return actual == scope })
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	owner := client.Client{Addr: addr, Token: f.owner}
	main := client.Client{Addr: addr, Token: f.main}
	device, err := client.NewDeviceClient(server.URL, deviceSession.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	claimReq := domain.WorkflowClaimRequest{RunID: run.RunID, Revision: plan.Revision, Digest: plan.Digest, Harness: harness}
	if _, err := device.ClaimWorkflowRun(ctx, projectID, claimReq); err != nil {
		t.Fatal(err)
	}
	startReq := domain.WorkflowStartRequest{
		RunID: run.RunID, Attempt: run.Attempt, Revision: plan.Revision,
		Digest: plan.Digest, Harness: harness, BaseCommit: plan.Spec.BaseCommit,
	}
	if _, err := device.StartWorkflowExecute(ctx, projectID, startReq); err != nil {
		t.Fatal(err)
	}

	first, err := owner.CreateRunSteer(ctx, projectID, run.RunID, run.Attempt, domain.SteerCreateRequest{Text: "first steer"})
	if err != nil || first.Status != domain.SteerStatusQueued || first.Actor != "owner" ||
		first.RunID != run.RunID || first.Attempt != run.Attempt || first.IssueID != run.IssueID || first.DeliveredAt != nil {
		t.Fatalf("owner create steer = %+v err=%v", first, err)
	}
	second, err := main.CreateRunSteer(ctx, projectID, run.RunID, run.Attempt, domain.SteerCreateRequest{Text: "second steer"})
	if err != nil || second.Status != domain.SteerStatusQueued || second.Actor != "main" || second.ID <= first.ID {
		t.Fatalf("main create steer = %+v err=%v", second, err)
	}
	if _, err := owner.CreateRunSteer(ctx, projectID, run.RunID, run.Attempt, domain.SteerCreateRequest{Text: " "}); !errors.Is(err, domain.Invalid) {
		t.Fatalf("blank create err = %v", err)
	}
	pendingPath := "/v2/projects/" + projectID + "/runs/" + run.RunID + "/attempts/1/steers/pending"
	if _, err := owner.Call(ctx, http.MethodPost, pendingPath, startReq); !errors.Is(err, domain.Denied) {
		t.Fatalf("owner pending call err = %v", err)
	}

	pending, err := device.PendingRunSteers(ctx, projectID, startReq)
	if err != nil || len(pending) != 2 || pending[0].ID != first.ID || pending[1].ID != second.ID {
		t.Fatalf("worker pending = %+v err=%v", pending, err)
	}
	written, err := device.ReportRunSteerState(ctx, projectID, startReq, first.ID,
		domain.SteerStateRequest{Status: domain.SteerStatusWrittenToPTY})
	if err != nil || written.Status != domain.SteerStatusWrittenToPTY || written.DeliveredAt == nil {
		t.Fatalf("written report = %+v err=%v", written, err)
	}
	if _, err := device.ReportRunSteerState(ctx, projectID, startReq, first.ID,
		domain.SteerStateRequest{Status: domain.SteerStatusDeliveryUnknown}); !errors.Is(err, domain.WrongState) {
		t.Fatalf("conflicting report err = %v", err)
	}
	fallback, err := device.ReportRunSteerState(ctx, projectID, startReq, second.ID,
		domain.SteerStateRequest{Status: domain.SteerStatusFallbackQueued, FallbackReason: domain.SteerFallbackAttached})
	if err != nil || fallback.Status != domain.SteerStatusFallbackQueued || fallback.FallbackReason != domain.SteerFallbackAttached || fallback.DeliveredAt != nil {
		t.Fatalf("attached fallback = %+v err=%v", fallback, err)
	}
	pending, err = device.PendingRunSteers(ctx, projectID, startReq)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after reports = %+v err=%v", pending, err)
	}
	list, err := owner.ListRunSteers(ctx, projectID, run.RunID, run.Attempt)
	if err != nil || len(list) != 2 || list[0].Status != domain.SteerStatusWrittenToPTY ||
		list[1].Status != domain.SteerStatusFallbackQueued || list[1].FallbackReason != domain.SteerFallbackAttached {
		t.Fatalf("list steers = %+v err=%v", list, err)
	}

	if _, err := pool.Exec(ctx, `UPDATE bean_v2_runs SET status='completed' WHERE run_id=$1`, run.RunID); err != nil {
		t.Fatal(err)
	}
	ended, err := owner.CreateRunSteer(ctx, projectID, run.RunID, run.Attempt, domain.SteerCreateRequest{Text: "late steer"})
	if err != nil || ended.Status != domain.SteerStatusFallbackQueued || ended.FallbackReason != domain.SteerFallbackRunEnded {
		t.Fatalf("ended run steer = %+v err=%v", ended, err)
	}
	if _, err := device.PendingRunSteers(ctx, projectID, startReq); !errors.Is(err, domain.WrongState) {
		t.Fatalf("pending on ended run err = %v", err)
	}
}
