package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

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
	expectHTTP := func(path, authorization string, body []byte, status int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, path, bytes.NewReader(body))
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
		expectHTTP(claimPath, "Bearer "+token, raw, http.StatusForbidden)
	}
	expectHTTP(claimPath, "Device "+worker.Ticket, append(bytes.Clone(raw[:len(raw)-1]), []byte(`,"harness":"fixture-harness"}`)...), http.StatusBadRequest)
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
	start := domain.WorkflowStartRequest{
		RunID: claim.RunID, Attempt: claim.Attempt, Revision: plan.Revision, Digest: plan.Digest, Harness: claim.Harness, BaseCommit: base,
	}
	expectManifest := func(device client.DeviceClient, r domain.WorkflowStartRequest, want error) {
		t.Helper()
		got, err := device.ReadWorkflowExecuteManifest(ctx, projectID, r)
		if !errors.Is(err, want) || !reflect.DeepEqual(got, domain.WorkflowExecuteManifest{}) {
			t.Fatalf("manifest disclosed a result or returned %v, want %v", err, want)
		}
	}
	expectManifest(admitted, start, domain.WrongState)
	expectManifest(defaultWorker, start, domain.Denied)
	expectManifest(unadmitted, start, domain.Denied)
	expectStart := func(device client.DeviceClient, r domain.WorkflowStartRequest, want error) {
		t.Helper()
		if _, err := device.StartWorkflowExecute(ctx, projectID, r); !errors.Is(err, want) {
			t.Fatalf("start returned %v, want %v", err, want)
		}
	}
	expectStart(defaultWorker, start, domain.Denied)
	expectStart(unadmitted, start, domain.Denied)
	expectHeartbeat := func(device client.DeviceClient, r domain.WorkflowStartRequest, want error) {
		t.Helper()
		if _, err := device.HeartbeatWorkflowExecute(ctx, projectID, r); !errors.Is(err, want) {
			t.Fatalf("heartbeat returned %v, want %v", err, want)
		}
	}
	expectHeartbeat(admitted, start, domain.WrongState)
	badStart := start
	badStart.BaseCommit = strings.Repeat("c", 40)
	expectStart(admitted, badStart, domain.Stale)
	badStart = start
	badStart.Attempt++
	expectStart(admitted, badStart, domain.Missing)
	badStart = start
	badStart.Harness = "another"
	expectStart(admitted, badStart, domain.Denied)
	startBody, err := json.Marshal(start)
	if err != nil {
		t.Fatal(err)
	}
	startPath := fmt.Sprintf("%s/v2/projects/%s/runs/%s/attempts/%d/start", server.URL, projectID, run.RunID, start.Attempt)
	expectHTTP(startPath, "Bearer "+f.owner, startBody, http.StatusForbidden)
	nonCanonical := fmt.Sprintf("%s/v2/projects/%s/runs/%s/attempts/0%d/start", server.URL, projectID, run.RunID, start.Attempt)
	expectHTTP(nonCanonical, "Device "+worker.Ticket, startBody, http.StatusBadRequest)

	started, err := admitted.StartWorkflowExecute(ctx, projectID, start)
	if err != nil || started.IssueID != claim.IssueID || started.Attempt != claim.Attempt || started.Status != "running" {
		t.Fatalf("exact start: %+v (%v)", started, err)
	}
	var heartbeat, replayHeartbeat time.Time
	if err := pool.QueryRow(ctx, `SELECT r.last_heartbeat_at FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
		WHERE r.run_id=$1 AND r.status='running' AND i.status='running'`, run.RunID).Scan(&heartbeat); err != nil || heartbeat.IsZero() {
		t.Fatalf("start must persist both running states and heartbeat: %v (%v)", heartbeat, err)
	}
	wantManifest := domain.WorkflowExecuteManifest{
		WorkflowStartReceipt: started, IssueKey: claim.IssueKey, Title: "Prepare", Role: "developer",
		WritePaths: claim.WritePaths, ChecksResolved: domain.WorkflowChecks{}, UpstreamDeliveries: claim.UpstreamDeliveries,
	}
	for range 2 {
		if manifest, err := admitted.ReadWorkflowExecuteManifest(ctx, projectID, start); err != nil || !reflect.DeepEqual(manifest, wantManifest) {
			t.Fatalf("missing exact approved manifest (%v)", err)
		}
	}
	expectManifest(unadmitted, start, domain.Denied)
	badManifest := start
	badManifest.BaseCommit = strings.Repeat("e", 40)
	expectManifest(admitted, badManifest, domain.Stale)
	manifestPath := strings.TrimSuffix(startPath, "/start") + "/execute-input-manifest"
	for _, test := range []struct {
		auth   string
		body   []byte
		status int
	}{
		{"Device " + worker.Ticket, startBody, http.StatusOK},
		{"Bearer " + f.main, startBody, http.StatusForbidden},
		{"Device " + worker.Ticket, append(bytes.Clone(startBody[:len(startBody)-1]), `,"harness":"fixture-harness"}`...), http.StatusBadRequest},
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, manifestPath, bytes.NewReader(test.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", test.auth)
		req.Header.Set("Content-Type", "application/json")
		reply, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		reply.Body.Close()
		if reply.StatusCode != test.status || reply.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("manifest HTTP status %d, want %d, or response may be cached", reply.StatusCode, test.status)
		}
	}
	if replay, err := admitted.StartWorkflowExecute(ctx, projectID, start); err != nil || replay != started {
		t.Fatalf("exact start replay: %+v (%v)", replay, err)
	}
	if err := pool.QueryRow(ctx, `SELECT last_heartbeat_at FROM bean_v2_runs WHERE run_id=$1`, run.RunID).
		Scan(&replayHeartbeat); err != nil || !replayHeartbeat.Equal(heartbeat) {
		t.Fatalf("start replay refreshed the heartbeat: %v vs %v (%v)", heartbeat, replayHeartbeat, err)
	}
	expectHeartbeat(defaultWorker, start, domain.Denied)
	expectHeartbeat(unadmitted, start, domain.Denied)
	badHeartbeat := start
	badHeartbeat.BaseCommit = strings.Repeat("d", 40)
	expectHeartbeat(admitted, badHeartbeat, domain.Stale)
	past := heartbeat.Add(-time.Minute)
	if _, err := pool.Exec(ctx, `UPDATE bean_v2_runs SET last_heartbeat_at=$2 WHERE run_id=$1`, run.RunID, past); err != nil {
		t.Fatal(err)
	}
	beat, err := admitted.HeartbeatWorkflowExecute(ctx, projectID, start)
	if err != nil || beat.WorkflowStartReceipt != started || !beat.LastHeartbeatAt.After(past) {
		t.Fatalf("running exact heartbeat: %+v (%v)", beat, err)
	}
	var persisted time.Time
	if err := pool.QueryRow(ctx, `SELECT r.last_heartbeat_at FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
		WHERE r.run_id=$1 AND r.status='running' AND i.status='running'`, run.RunID).Scan(&persisted); err != nil || !persisted.Equal(beat.LastHeartbeatAt) {
		t.Fatalf("heartbeat must only refresh the running clock: %v (%v)", persisted, err)
	}
	expectClaim(admitted, request, domain.WrongState)
	if _, err := pool.Exec(ctx, `UPDATE bean_v2_runs SET status='needs_check' WHERE run_id=$1`, run.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE bean_v2_issues SET status='needs_check' WHERE issue_id=$1`, claim.IssueID); err != nil {
		t.Fatal(err)
	}
	expectHeartbeat(admitted, start, domain.WrongState)
	expectStart(admitted, start, domain.WrongState)
	expectManifest(admitted, start, domain.WrongState)
	if err := pool.QueryRow(ctx, `SELECT r.last_heartbeat_at FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
		WHERE r.run_id=$1 AND r.status='needs_check' AND i.status='needs_check'`, run.RunID).Scan(&persisted); err != nil || !persisted.Equal(beat.LastHeartbeatAt) {
		t.Fatalf("late signal changed the held attempt: %v (%v)", persisted, err)
	}
	if err := owner.RevokeDevice(ctx, worker.Device, worker.Generation); err != nil {
		t.Fatal(err)
	}
	expectClaim(admitted, request, domain.InvalidDeviceTicket)
	expectStart(admitted, start, domain.InvalidDeviceTicket)
	expectHeartbeat(admitted, start, domain.InvalidDeviceTicket)
}
