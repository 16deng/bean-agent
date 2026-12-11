package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRD02WorkflowExecuteClaimHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	origin := "http://" + f.addr
	const projectID = "claim-fixture"
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: projectID, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}
	plan, err := owner.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Claim exact prepared work", BaseCommit: base, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{{IssueKey: "prepare", Title: "Prepare", Role: "developer", WritePaths: []string{"README.md"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
		t.Fatal(err)
	}
	run, err := owner.DelegateWorkflowRun(ctx, projectID, domain.WorkflowRunRequest{
		Revision: plan.Revision, Digest: plan.Digest, IssueKey: "prepare", IdempotencyKey: "execute",
	})
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := client.NewPairing(origin)
	if err != nil {
		t.Fatal(err)
	}
	pair := func(name string) domain.DeviceSession {
		t.Helper()
		code, err := owner.PairDevice(ctx, name, 300)
		if err != nil {
			t.Fatal(err)
		}
		session, err := pairing.Redeem(ctx, code)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	worker, other := pair("allowed-fixture-worker"), pair("other-fixture-worker")
	request := domain.WorkflowClaimRequest{RunID: run.RunID, Revision: plan.Revision, Digest: plan.Digest, Harness: "fixture-harness"}
	defaultWorker, err := client.NewDeviceClient(origin, worker.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := defaultWorker.ClaimWorkflowRun(ctx, projectID, request); !errors.Is(err, domain.Denied) {
		t.Fatalf("default control server must deny claim without a proven profile: %v", err)
	}

	pool, err := pgxpool.New(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// A fixture policy stands in for the control-side trusted Harness profile.
	legacyWorker := strings.Repeat("w", 40)
	profile := domain.WorkflowClaimScope{ProjectID: projectID, Device: worker.Device, Generation: worker.Generation,
		Harness: request.Harness, Role: "developer", Kind: "execute"}
	handler, err := control.NewWithWorkflowAdmission(&postgres.Store{Pool: pool}, f.owner, f.main, legacyWorker, nil, nil,
		func(scope domain.WorkflowClaimScope) bool { return scope == profile })
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	admitted, err := client.NewDeviceClient(server.URL, worker.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	unadmitted, err := client.NewDeviceClient(server.URL, other.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	expectClaim := func(device client.DeviceClient, r domain.WorkflowClaimRequest, want error) {
		t.Helper()
		if _, err := device.ClaimWorkflowRun(ctx, projectID, r); !errors.Is(err, want) {
			t.Fatalf("claim returned %v, want %v", err, want)
		}
	}
	expectClaim(unadmitted, request, domain.Denied)
	changed := request
	changed.Harness = "unverified"
	expectClaim(admitted, changed, domain.Denied)
	changed = request
	changed.Digest = strings.Repeat("b", 64)
	expectClaim(admitted, changed, domain.Stale)
	claimPath := server.URL + "/v2/projects/" + projectID + "/runs/" + run.RunID + "/claim"
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	expectHTTP := func(authorization string, body []byte, status int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, claimPath, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", authorization)
		req.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("claim returned HTTP %d, want %d", response.StatusCode, status)
		}
	}
	for _, token := range []string{f.owner, f.main, legacyWorker} {
		expectHTTP("Bearer "+token, raw, http.StatusForbidden)
	}
	expectHTTP("Device "+worker.Ticket, append(bytes.Clone(raw[:len(raw)-1]), []byte(`,"harness":"fixture-harness"}`)...), http.StatusBadRequest)
	if _, err := pool.Exec(ctx, `UPDATE bean_v2_issues SET write_paths=ARRAY['unapproved.txt'] WHERE issue_id=$1`, run.IssueID); err != nil {
		t.Fatal(err)
	}
	expectClaim(admitted, request, domain.BadArtifact)
	if _, err := pool.Exec(ctx, `UPDATE bean_v2_issues SET write_paths=ARRAY['README.md'] WHERE issue_id=$1`, run.IssueID); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := pool.QueryRow(ctx, `SELECT status FROM bean_v2_runs WHERE run_id=$1 AND worker_device IS NULL`, run.RunID).
		Scan(&state); err != nil || state != "queued" {
		t.Fatalf("refused assignment changed queued Run: %s (%v)", state, err)
	}
	claim, err := admitted.ClaimWorkflowRun(ctx, projectID, request)
	if err != nil || claim.Attempt != run.Attempt || claim.BaseCommit != base || claim.Device != worker.Device ||
		claim.Generation != worker.Generation || !reflect.DeepEqual(claim.WritePaths, []string{"README.md"}) {
		t.Fatalf("trusted fixture claim: %+v (%v)", claim, err)
	}
	if replay, err := admitted.ClaimWorkflowRun(ctx, projectID, request); err != nil || !reflect.DeepEqual(replay, claim) {
		t.Fatalf("exact claim replay: %+v (%v)", replay, err)
	}
	if err := owner.RevokeDevice(ctx, worker.Device, worker.Generation); err != nil {
		t.Fatal(err)
	}
	expectClaim(admitted, request, domain.InvalidDeviceTicket)
}
