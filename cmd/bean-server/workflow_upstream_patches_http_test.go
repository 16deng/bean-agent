package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

func TestRD02WorkflowExecuteUpstreamPatchesHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	const projectID, harness = "patch-http", "fixture"
	owner := client.Client{Addr: f.addr, Token: f.owner}
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: projectID, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}
	plan, err := owner.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Read only signed dependencies", BaseCommit: base, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{
			{IssueKey: "target", Title: "Target", Role: "developer", DependsOn: []string{"middle"}},
			{IssueKey: "unrelated", Title: "Unrelated", Role: "developer", WritePaths: []string{"unrelated.txt"}},
			{IssueKey: "middle", Title: "Middle", Role: "developer", WritePaths: []string{"middle.txt"}, DependsOn: []string{"source"}},
			{IssueKey: "source", Title: "Source", Role: "developer", WritePaths: []string{"source.txt"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
		t.Fatal(err)
	}

	pool, err := pgxpool.New(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// This synthetic profile admits both paired devices. Only one is assigned.
	legacy := strings.Repeat("w", 40)
	handler, err := control.NewWithWorkflowAdmission(&postgres.Store{Pool: pool}, f.owner, f.main, legacy, nil, nil,
		func(scope domain.WorkflowClaimScope) bool {
			return scope.ProjectID == projectID && scope.Harness == harness && scope.Role == "developer" && scope.Kind == "execute"
		})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	pairing, err := client.NewPairing(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	pair := func(name string) (domain.DeviceSession, client.DeviceClient) {
		t.Helper()
		code, err := owner.PairDevice(ctx, name, 300)
		if err != nil {
			t.Fatal(err)
		}
		session, err := pairing.Redeem(ctx, code)
		if err != nil {
			t.Fatal(err)
		}
		device, err := client.NewDeviceClient(server.URL, session.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		return session, device
	}
	session, worker := pair("patch-reader")
	_, other := pair("other-reader")
	noProfile, err := client.NewDeviceClient("http://"+f.addr, session.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	refuse := func(d client.DeviceClient, r domain.WorkflowStartRequest, want error) {
		t.Helper()
		got, err := d.ReadWorkflowExecuteUpstreamPatches(ctx, projectID, r)
		if !errors.Is(err, want) || got != nil {
			t.Fatalf("refused read returned %d patches and %v, want nil and %v", len(got), err, want)
		}
	}
	start := func(issue string) (domain.WorkflowRunReceipt, domain.WorkflowStartRequest) {
		t.Helper()
		run, err := owner.DelegateWorkflowRun(ctx, projectID, domain.WorkflowRunRequest{
			Revision: plan.Revision, Digest: plan.Digest, IssueKey: issue, IdempotencyKey: "execute",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := worker.ClaimWorkflowRun(ctx, projectID, domain.WorkflowClaimRequest{
			RunID: run.RunID, Revision: plan.Revision, Digest: plan.Digest, Harness: harness,
		}); err != nil {
			t.Fatal(err)
		}
		request := domain.WorkflowStartRequest{RunID: run.RunID, Attempt: run.Attempt, Revision: plan.Revision,
			Digest: plan.Digest, Harness: harness, BaseCommit: base}
		refuse(worker, request, domain.WrongState)
		if _, err := worker.StartWorkflowExecute(ctx, projectID, request); err != nil {
			t.Fatal(err)
		}
		return run, request
	}
	complete := func(key string) domain.WorkflowUpstreamPatch {
		t.Helper()
		run, request := start(key)
		if len(run.UpstreamDeliveries) == 0 {
			got, err := worker.ReadWorkflowExecuteUpstreamPatches(ctx, projectID, request)
			if err != nil || got == nil || len(got) != 0 {
				t.Fatalf("root must return an empty array (%v)", err)
			}
		}
		patch := fmt.Sprintf("diff --git a/%[1]s.txt b/%[1]s.txt\n--- a/%[1]s.txt\n+++ b/%[1]s.txt\n@@ -1 +1 @@\n-old\n+%[1]s input\n", key)
		receipt, err := worker.CompleteWorkflowExecute(ctx, domain.WorkflowExecuteCompletion{
			ProjectID: projectID, PlanRevision: plan.Revision, PlanDigest: plan.Digest, RunID: run.RunID,
			IssueID: run.IssueID, Attempt: run.Attempt, CompletionKey: "finish",
			WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{
				PatchText: patch, Checks: []domain.WorkflowCheckResult{}, Summary: "private summary",
			},
			WorkNote: "private work note",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.AcceptWorkflowDelivery(ctx, projectID, receipt.DeliveryID, receipt.DeliveryDigest); err != nil {
			t.Fatal(err)
		}
		refuse(worker, request, domain.WrongState)
		return domain.WorkflowUpstreamPatch{
			WorkflowUpstreamDelivery: domain.WorkflowUpstreamDelivery{IssueKey: key, DeliveryID: receipt.DeliveryID, Digest: receipt.DeliveryDigest},
			PatchText:                patch, PatchSHA: domain.Hash([]byte(patch)),
		}
	}
	source, middle := complete("source"), complete("middle")
	unrelated := complete("unrelated")
	_, request := start("target")
	ledger := func() string {
		t.Helper()
		var snapshot string
		err := pool.QueryRow(ctx, `SELECT jsonb_build_array(
			(SELECT jsonb_agg(r ORDER BY run_id) FROM bean_v2_runs r),
			(SELECT jsonb_agg(i ORDER BY issue_id) FROM bean_v2_issues i),
			(SELECT jsonb_agg(d ORDER BY delivery_id) FROM bean_v2_deliveries d),
			(SELECT count(*) FROM bean_v2_knowledge_reads))::text`).Scan(&snapshot)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	before := ledger()
	for range 2 {
		got, err := worker.ReadWorkflowExecuteUpstreamPatches(ctx, projectID, request)
		if err != nil || !reflect.DeepEqual(got, []domain.WorkflowUpstreamPatch{source, middle}) {
			t.Fatalf("expected signed source and middle in order, got %d patches (%v)", len(got), err)
		}
	}
	refuse(other, request, domain.Denied)
	refuse(noProfile, request, domain.Denied)
	bad := request
	bad.Attempt++
	refuse(worker, bad, domain.Missing)
	bad = request
	bad.BaseCommit = strings.Repeat("b", 40)
	refuse(worker, bad, domain.Stale)
	bad = request
	bad.Digest = strings.Repeat("c", 64)
	refuse(worker, bad, domain.Stale)
	bad = request
	bad.Harness = "unverified"
	refuse(worker, bad, domain.Denied)

	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("%s/v2/projects/%s/runs/%s/attempts/%d/execute-upstream-patches", server.URL, projectID, request.RunID, request.Attempt)
	checkHTTP := func(url, authorization string, data []byte, status int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", authorization)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("expected uncached HTTP %d, got %d (%v)", status, res.StatusCode, err)
		}
		if bytes.Contains(raw, []byte("private")) || bytes.Contains(raw, []byte(unrelated.DeliveryID)) || bytes.Contains(raw, []byte(session.Ticket)) {
			t.Fatal("upstream read leaked unrelated evidence or credentials")
		}
		if status != http.StatusOK {
			var fault map[string]string
			if json.Unmarshal(raw, &fault) != nil || len(fault) != 1 || fault["error"] == "" {
				t.Fatal("refused read must return only a fault")
			}
		}
	}
	auth := "Device " + session.Ticket
	checkHTTP(path, auth, body, http.StatusOK)
	for _, token := range []string{f.owner, f.main, legacy} {
		checkHTTP(path, "Bearer "+token, body, http.StatusForbidden)
	}
	checkHTTP(strings.Replace(path, "/attempts/1/", "/attempts/01/", 1), auth, body, http.StatusBadRequest)
	checkHTTP(strings.Replace(path, projectID, "%70atch-http", 1), auth, body, http.StatusBadRequest)
	checkHTTP(path+"?issue_key=unrelated", auth, body, http.StatusBadRequest)
	checkHTTP(path, auth, append(bytes.Clone(body[:len(body)-1]), `,"harness":"fixture"}`...), http.StatusBadRequest)
	checkHTTP(path, auth, append(bytes.Clone(body[:len(body)-1]), `,"issue_key":"unrelated"}`...), http.StatusBadRequest)
	if ledger() != before {
		t.Fatal("repeated or refused reads changed the ledger")
	}
	if _, err := pool.Exec(ctx, `UPDATE bean_v2_deliveries SET accepted_at=NULL,accepted_by=NULL WHERE delivery_id=$1`, source.DeliveryID); err != nil {
		t.Fatal(err)
	}
	refuse(worker, request, domain.WrongState)
	// The middle patch can be read before the corrupted transitive source.
	// Do not return either when the signed evidence no longer matches.
	if _, err := pool.Exec(ctx, `UPDATE bean_v2_deliveries SET accepted_at=now(),accepted_by='owner',patch_text='damaged' WHERE delivery_id=$1`, source.DeliveryID); err != nil {
		t.Fatal(err)
	}
	refuse(worker, request, domain.BadArtifact)
	checkHTTP(path, auth, body, http.StatusConflict)
	if _, err := pool.Exec(ctx, `UPDATE bean_v2_runs SET status='needs_check' WHERE run_id=$1`, request.RunID); err != nil {
		t.Fatal(err)
	}
	refuse(worker, request, domain.WrongState)
	if err := owner.RevokeDevice(ctx, session.Device, session.Generation); err != nil {
		t.Fatal(err)
	}
	refuse(worker, request, domain.InvalidDeviceTicket)
	checkHTTP(path, auth, body, http.StatusUnauthorized)
}
