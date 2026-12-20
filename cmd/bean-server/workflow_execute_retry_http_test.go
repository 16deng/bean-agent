package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/control"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func TestRD02WorkflowExecuteRetryHTTP(t *testing.T) {
	ctx := t.Context()
	store, err := postgres.Open(ctx, database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const projectID = "owner-execute-retry"
	ownerToken, mainToken, workerToken := strings.Repeat("o", 40), strings.Repeat("m", 40), strings.Repeat("w", 40)
	// The fixture admits only execute work under the selected project and
	// harness. No physical worker or Harness process is used in this test.
	handler, err := control.NewWithWorkflowAdmission(store, ownerToken, mainToken, workerToken, nil, nil,
		func(scope domain.WorkflowClaimScope) bool {
			return scope.ProjectID == projectID && scope.Kind == "execute" && scope.Harness == "fixture-harness"
		})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	owner := client.Client{Addr: addr, Token: ownerToken}
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: projectID, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}
	spec := domain.WorkflowPlanSpec{
		Goal: "Update the guide", BaseCommit: base, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{{IssueKey: "guide", Title: "Guide", Role: "developer", WritePaths: []string{"guide.txt"}}},
	}
	approve := func() domain.WorkflowPlan {
		t.Helper()
		plan, err := owner.DraftWorkflowPlan(ctx, projectID, spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	plan := approve()
	old, err := owner.DelegateWorkflowRun(ctx, projectID, domain.WorkflowRunRequest{
		Revision: plan.Revision, Digest: plan.Digest, IssueKey: "guide", IdempotencyKey: "initial-execute",
	})
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := client.NewPairing(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	pair := func(name string) (domain.DeviceSession, client.DeviceClient) {
		t.Helper()
		envelope, err := owner.PairDevice(ctx, name, 300)
		if err != nil {
			t.Fatal(err)
		}
		session, err := pairing.Redeem(ctx, envelope)
		if err != nil {
			t.Fatal(err)
		}
		device, err := client.NewDeviceClient(server.URL, session.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		return session, device
	}
	session, original := pair("original-fixture")
	claimStart := func(d client.DeviceClient, run domain.WorkflowRunReceipt) {
		t.Helper()
		claim, err := d.ClaimWorkflowRun(ctx, projectID, domain.WorkflowClaimRequest{
			Revision: run.PlanRevision, Digest: run.PlanDigest, RunID: run.RunID, Harness: "fixture-harness",
		})
		if err != nil || claim.RunID != run.RunID || claim.Attempt != run.Attempt {
			t.Fatalf("fixture claim: %+v (%v)", claim, err)
		}
		started, err := d.StartWorkflowExecute(ctx, projectID, domain.WorkflowStartRequest{
			RunID: run.RunID, Attempt: run.Attempt, Revision: run.PlanRevision, Digest: run.PlanDigest,
			Harness: "fixture-harness", BaseCommit: base,
		})
		if err != nil || started.Status != "running" || started.Attempt != run.Attempt {
			t.Fatalf("fixture start: %+v (%v)", started, err)
		}
	}
	claimStart(original, old)
	request := domain.WorkflowExecuteRetryRequest{
		WorkflowRunRequest: domain.WorkflowRunRequest{Revision: plan.Revision, Digest: plan.Digest, IssueKey: old.IssueKey, IdempotencyKey: "owner-checked"},
		PreviousRunID:      old.RunID, PreviousAttempt: old.Attempt, BaseCommit: base,
		WorkerStopped: true, StoppedEvidence: "Owner observed fixture exit. 已停止 🧪",
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/execute-retry", projectID, old.RunID, old.Attempt)
	encode := func(r domain.WorkflowExecuteRetryRequest) string {
		t.Helper()
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	raw := encode(request)
	send := func(path, body string, wantStatus int, auth ...string) map[string]json.RawMessage {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for _, header := range auth {
			req.Header.Add("Authorization", header)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var response map[string]json.RawMessage
		if err := json.NewDecoder(res.Body).Decode(&response); err != nil || res.StatusCode != wantStatus ||
			res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("retry HTTP %d, cache=%q, decode=%v, want %d JSON no-store", res.StatusCode, res.Header.Get("Cache-Control"), err, wantStatus)
		}
		return response
	}
	reject := func(path, body string, status int, want domain.Fault, auth ...string) {
		t.Helper()
		response := send(path, body, status, auth...)
		var got domain.Fault
		if len(response) != 1 || json.Unmarshal(response["error"], &got) != nil || got != want {
			t.Fatalf("retry HTTP %d returned %v or unexpected fields, want %v", status, got, want)
		}
	}
	ownerAuth := "Bearer " + ownerToken
	reject(path, raw, http.StatusConflict, domain.WrongState, ownerAuth)
	if _, err := store.Pool.Exec(ctx, `UPDATE bean_v2_runs SET last_heartbeat_at=statement_timestamp()-interval '30 seconds' WHERE run_id=$1`, old.RunID); err != nil {
		t.Fatal(err)
	}
	lost, err := store.ScanWorkflowLoss(ctx, time.Second, 1)
	if err != nil || len(lost) != 1 || lost[0].RunID != old.RunID {
		t.Fatalf("fixture loss sweep: %+v (%v)", lost, err)
	}
	reject(path, raw, http.StatusUnauthorized, "unauthenticated")
	reject(path, raw, http.StatusUnauthorized, "unauthenticated", ownerAuth, ownerAuth)
	reject(path, raw, http.StatusUnauthorized, "unauthenticated", "Bearer not-the-owner")
	for _, auth := range []string{"Bearer " + mainToken, "Bearer " + workerToken, "Device " + session.Ticket} {
		reject(path, raw, http.StatusForbidden, domain.Denied, auth)
	}
	for _, attempt := range []string{"0", "01", "+1", "%31", "2147483648"} {
		reject(strings.Replace(path, "/attempts/1/", "/attempts/"+attempt+"/", 1), raw, http.StatusBadRequest, domain.Invalid, ownerAuth)
	}
	reject(strings.Replace(path, "/attempts/1/", "/attempts/2/", 1), raw, http.StatusConflict, domain.WrongAttempt, ownerAuth)
	reject(strings.Replace(path, old.RunID, "different-run", 1), raw, http.StatusConflict, domain.WrongAttempt, ownerAuth)
	reject(strings.Replace(path, projectID, "missing-project", 1), raw, http.StatusNotFound, domain.Missing, ownerAuth)
	for _, body := range []string{
		"null", "{}", raw + " {}",
		raw[:len(raw)-1] + `,"previous_attempt":1}`,
		raw[:len(raw)-1] + `,"previous_run_id":"` + old.RunID + `"}`,
		raw[:len(raw)-1] + `,"project_id":"` + projectID + `"}`,
		strings.Replace(raw, `"worker_stopped":true`, `"worker_stopped":true,"worker_stopped":true`, 1),
		strings.Replace(raw, `"worker_stopped":true`, `"worker_stopped":false`, 1),
		strings.Replace(raw, `"worker_stopped":true`, `"worker_stopped":null`, 1),
		strings.Replace(raw, `"worker_stopped":true,`, "", 1),
		strings.Replace(raw, "🧪", `\ud800`, 1),
	} {
		reject(path, body, http.StatusBadRequest, domain.Invalid, ownerAuth)
	}
	changed := request
	changed.BaseCommit = strings.Repeat("c", 40)
	reject(path, encode(changed), http.StatusConflict, domain.Stale, ownerAuth)
	changed = request
	changed.Digest = strings.Repeat("d", 64)
	reject(path, encode(changed), http.StatusConflict, domain.Stale, ownerAuth)
	if _, err := store.Pool.Exec(ctx, `ALTER TABLE bean_v2_issues ADD CONSTRAINT fixture_blocks_retry CHECK (status<>'ready')`); err != nil {
		t.Fatal(err)
	}
	reject(path, raw, http.StatusInternalServerError, "internal_error", ownerAuth)
	if _, err := store.Pool.Exec(ctx, `ALTER TABLE bean_v2_issues DROP CONSTRAINT fixture_blocks_retry`); err != nil {
		t.Fatal(err)
	}
	checkAudit := func(wantRuns, wantReceipts int) {
		t.Helper()
		var runs, receipts int
		if err := store.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM bean_v2_runs WHERE issue_id=$1),
			(SELECT count(*) FROM bean_v2_execute_retry_receipts WHERE previous_run_id=$2 AND previous_attempt=$3 AND stopped_evidence=$4)`,
			old.IssueID, old.RunID, old.Attempt, request.StoppedEvidence).
			Scan(&runs, &receipts); err != nil || runs != wantRuns || receipts != wantReceipts {
			t.Fatalf("retry state has %d Runs and %d audit receipts (%v), want %d/%d", runs, receipts, err, wantRuns, wantReceipts)
		}
	}
	checkAudit(1, 0)

	// Discard the first wire receipt, then recover the same decision concurrently.
	raw = strings.Replace(raw, "🧪", `\ud83e\uddea`, 1)
	send(path, raw, http.StatusOK, ownerAuth)
	var receipts [6]domain.WorkflowExecuteRetryReceipt
	var failures [6]error
	var clients sync.WaitGroup
	for i := range receipts {
		clients.Go(func() { receipts[i], failures[i] = owner.RetryWorkflowExecute(ctx, projectID, request) })
	}
	clients.Wait()
	got := receipts[0]
	for i, receipt := range receipts {
		if failures[i] != nil || !reflect.DeepEqual(receipt, got) {
			t.Fatalf("retry receipt %d: %+v (%v)", i, receipt, failures[i])
		}
	}
	if got.RunID == old.RunID || got.PreviousRunID != old.RunID || got.Attempt != old.Attempt+1 || got.PreviousAttempt != old.Attempt ||
		got.BaseCommit != base || got.IssueID != old.IssueID || got.StoppedEvidence != request.StoppedEvidence || got.CheckedBy != "owner" {
		t.Fatalf("wrong durable decision %+v", got)
	}
	checkAudit(2, 1)
	changed = request
	changed.StoppedEvidence += " Changed."
	reject(path, encode(changed), http.StatusConflict, domain.KeyConflict, ownerAuth)
	changed = request
	changed.IdempotencyKey = "second-decision"
	reject(path, encode(changed), http.StatusConflict, domain.WrongState, ownerAuth)

	_, replacement := pair("replacement-fixture")
	claimStart(replacement, got.WorkflowRunReceipt)
	late := domain.WorkflowExecuteCompletion{
		ProjectID: projectID, PlanRevision: old.PlanRevision, PlanDigest: old.PlanDigest, IssueID: old.IssueID,
		RunID: old.RunID, Attempt: old.Attempt, CompletionKey: "late-fixture",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{
			PatchText: "diff --git a/guide.txt b/guide.txt\n--- a/guide.txt\n+++ b/guide.txt\n@@ -1 +1 @@\n-before\n+after\n",
			Summary:   "Archived fixture patch", Checks: []domain.WorkflowCheckResult{},
		},
		WorkNote: "Archived fixture note",
	}
	evidence, err := original.CompleteWorkflowExecute(ctx, late)
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := owner.WorkflowDelivery(ctx, projectID, evidence.DeliveryID)
	if err != nil || delivery.Current || delivery.RunID != old.RunID || delivery.Attempt != old.Attempt {
		t.Fatalf("late evidence changed active scope: %+v (%v)", delivery, err)
	}
	var oldState, newState string
	if err := store.Pool.QueryRow(ctx, `SELECT (SELECT status FROM bean_v2_runs WHERE run_id=$1),
		(SELECT status FROM bean_v2_runs WHERE run_id=$2)`, old.RunID, got.RunID).
		Scan(&oldState, &newState); err != nil || oldState != "needs_check" || newState != "running" {
		t.Fatalf("unexpected Run states %s/%s (%v)", oldState, newState, err)
	}
	approve()
	archived, err := owner.RetryWorkflowExecute(ctx, projectID, request)
	if err != nil || !reflect.DeepEqual(archived, got) {
		t.Fatalf("archived decision changed: %+v (%v)", archived, err)
	}
	checkAudit(2, 1)
}
