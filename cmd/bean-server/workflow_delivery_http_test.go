//go:build linux || darwin

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestRD02WorkflowDeliveryHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const projectID = "proj_delivery_fixture"
	const otherID = "proj_delivery_other"
	baseCommit := strings.Repeat("a", 40)
	for _, id := range []string{projectID, otherID} {
		if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: id, Name: id, InitialCommit: baseCommit}); err != nil {
			t.Fatal(err)
		}
	}
	spec := domain.WorkflowPlanSpec{
		Goal: "Update the fixture", BaseCommit: baseCommit, Acceptor: "owner", Reviewer: "reviewer",
		Issues: []domain.WorkflowIssueSpec{
			{IssueKey: "doc", Title: "Update docs", Role: "developer", WritePaths: []string{"README.md"}},
		},
	}
	plan, err := main.DraftWorkflowPlan(ctx, projectID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var issueID string
	if err := conn.QueryRow(ctx, `SELECT issue_id FROM bean_v2_issues
		WHERE project_id=$1 AND plan_revision=$2 AND issue_key='doc'`, projectID, plan.Revision).Scan(&issueID); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	oldEvidence := domain.WorkflowDeliveryEvidence{
		PatchText: "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-before\n+原版\n",
		Checks: []domain.WorkflowCheckResult{
			{Argv: []string{"go", "test", "./..."}, Exit: 0, Output: "go test: PASS\r\n"},
			{Argv: []string{"printf", "%s", ""}, Exit: 0, Output: ""},
		},
		Summary: "Update fixture docs",
	}
	seedDelivery := func(deliveryID, runID string, attempt int, evidence domain.WorkflowDeliveryEvidence) string {
		t.Helper()
		patchSHA, digest, err := evidence.Digests()
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO bean_v2_runs (run_id, issue_id, attempt, kind, idempotency_key, request_payload_sha256, status)
			VALUES ($1,$2,$3,'execute',$1,$4,'completed')`, runID, issueID, attempt, plan.Digest)
		exec(`INSERT INTO bean_v2_deliveries (delivery_id,run_id,issue_id,attempt,completion_key,payload_sha256,
			patch_text,patch_sha256,checks_json,summary,delivery_digest) VALUES ($1,$2,$3,$4,$1,$5,$6,$7,$8,$9,$10)`,
			deliveryID, runID, issueID, attempt, digest, evidence.PatchText, patchSHA, evidence.Checks, evidence.Summary, digest)
		return digest
	}
	const originalID, replacementID = "delivery-fixture-a1", "delivery-fixture-a2"
	oldDigest := seedDelivery(originalID, "run-fixture-1", 1, oldEvidence)
	exec(`INSERT INTO bean_v2_runs (run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,
		target_delivery_id,target_delivery_sha256,status) VALUES
		('run-fixture-2',$1,2,'review','fixture-review',$2,$3,$4,'completed')`, issueID, plan.Digest, originalID, oldDigest)
	exec(`UPDATE bean_v2_deliveries SET review_run_id='run-fixture-2', review_verdict='approved'
		WHERE delivery_id=$1`, originalID)
	exec(`UPDATE bean_v2_issues SET current_delivery_id=$1,status='awaiting_accept' WHERE issue_id=$2`, originalID, issueID)

	first, err := owner.WorkflowDelivery(ctx, projectID, originalID)
	if err != nil || !first.Current || first.PlanRevision != plan.Revision || first.PlanDigest != plan.Digest ||
		first.BaseCommit != baseCommit || first.IssueID != issueID || first.IssueKey != "doc" || first.RunID != "run-fixture-1" ||
		first.Attempt != 1 || first.DeliveryDigest != oldDigest || first.ReviewVerdict == nil || *first.ReviewVerdict != "approved" ||
		first.IssueStatus != "awaiting_accept" || first.AcceptedAt != nil || !reflect.DeepEqual(first.WorkflowDeliveryEvidence, oldEvidence) {
		t.Fatalf("unexpected original delivery: %+v (%v)", first, err)
	}
	coordinatorRead, err := main.WorkflowDelivery(ctx, projectID, originalID)
	if err != nil || !reflect.DeepEqual(coordinatorRead, first) {
		t.Fatalf("main read differs from owner read: %+v (%v)", coordinatorRead, err)
	}
	readStdio := func(token, project, deliveryID, fault string) map[string]any {
		t.Helper()
		args, err := json.Marshal(map[string]string{"project_id": project, "delivery_id": deliveryID})
		if err != nil {
			t.Fatal(err)
		}
		call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"bean_get_delivery","arguments":` + string(args) + `}}`
		return runMCP(t, f.addr, token, mcpInitialize, call)[1].check(t, fault)
	}
	assertStdio := func(delivery domain.WorkflowDelivery) {
		t.Helper()
		fields := readStdio(f.main, projectID, delivery.DeliveryID, "")
		want, err := json.Marshal(delivery)
		if err != nil {
			t.Fatal(err)
		}
		var expected map[string]any
		if err := json.Unmarshal(want, &expected); err != nil || !reflect.DeepEqual(fields, expected) {
			t.Fatalf("exact MCP delivery differs from the verified control response: %+v (%v)", fields, err)
		}
	}
	t.Run("MCP current and wrong project", func(t *testing.T) {
		assertStdio(first)
		readStdio(f.main, otherID, originalID, string(domain.Missing))
		readStdio("fixture-unauthorized", projectID, originalID, "unauthenticated")
	})
	if _, err := main.WorkflowDelivery(ctx, otherID, originalID); !errors.Is(err, domain.Missing) {
		t.Fatalf("cross-project read: %v", err)
	}
	pairing, err := client.NewPairing("http://" + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := owner.PairDevice(ctx, "fixture-worker", 300)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := pairing.Redeem(ctx, envelope)
	if err != nil {
		t.Fatal(err)
	}
	path := "/v2/projects/" + projectID + "/deliveries/" + originalID
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+f.addr+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Device "+worker.Ticket)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var denied struct{ Error domain.Fault }
	if err := json.NewDecoder(response.Body).Decode(&denied); response.StatusCode != http.StatusForbidden ||
		err != nil || denied.Error != domain.Denied {
		t.Fatalf("device read: HTTP %d, %v (%v)", response.StatusCode, denied.Error, err)
	}

	newEvidence := oldEvidence
	newEvidence.PatchText = strings.ReplaceAll(oldEvidence.PatchText, "原版", "修订版")
	newEvidence.Summary = "Rework fixture docs"
	newDigest := seedDelivery(replacementID, "run-fixture-3", 3, newEvidence)
	exec(`UPDATE bean_v2_issues SET current_delivery_id=$1,status='in_review' WHERE issue_id=$2`, replacementID, issueID)
	old, err := main.WorkflowDelivery(ctx, projectID, originalID)
	if err != nil || old.Current || old.DeliveryDigest != first.DeliveryDigest || old.PatchSHA != first.PatchSHA ||
		old.ReviewVerdict == nil || *old.ReviewVerdict != "approved" || !reflect.DeepEqual(old.WorkflowDeliveryEvidence, oldEvidence) {
		t.Fatalf("archived delivery changed or remained current: %+v (%v)", old, err)
	}
	replacement, err := owner.WorkflowDelivery(ctx, projectID, replacementID)
	if err != nil || !replacement.Current || replacement.Attempt != 3 || replacement.DeliveryDigest != newDigest ||
		replacement.DeliveryDigest == oldDigest || replacement.ReviewVerdict != nil || replacement.IssueStatus != "in_review" ||
		!reflect.DeepEqual(replacement.WorkflowDeliveryEvidence, newEvidence) {
		t.Fatalf("unexpected replacement delivery: %+v (%v)", replacement, err)
	}
	t.Run("MCP archived and current replacement", func(t *testing.T) {
		assertStdio(old)
		assertStdio(replacement)
	})
	const nextToken = "fixture-coordinator-next-auth-token"
	if _, err := owner.Call(ctx, http.MethodPost, "/v1/threads/ledger/main", domain.MainHandoff{
		ExpectedEpoch: 1, Name: "next-fixture-main", Digest: domain.Hash([]byte(nextToken)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := main.WorkflowDelivery(ctx, projectID, originalID); !errors.Is(err, domain.Fault("unauthenticated")) {
		t.Fatalf("retired credential read: %v", err)
	}
	t.Run("MCP retired credential", func(t *testing.T) {
		readStdio(f.main, projectID, originalID, "unauthenticated")
	})
	newMain := client.Client{Addr: f.addr, Token: nextToken}
	if _, err := newMain.WorkflowDelivery(ctx, projectID, originalID); err != nil {
		t.Fatalf("new coordinator read: %v", err)
	}
	nextPlan, err := newMain.DraftWorkflowPlan(ctx, projectID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, nextPlan.Revision, nextPlan.Digest); err != nil {
		t.Fatal(err)
	}
	superseded, err := owner.WorkflowDelivery(ctx, projectID, replacementID)
	if err != nil || superseded.Current || superseded.PlanRevision != plan.Revision || superseded.DeliveryDigest != newDigest {
		t.Fatalf("superseded plan delivery changed or remained current: %+v (%v)", superseded, err)
	}
	exec(`UPDATE bean_v2_deliveries SET checks_json=jsonb_set(checks_json,'{0,output}',to_jsonb($2::text))
		WHERE delivery_id=$1`, originalID, "tampered check output")
	if _, err := owner.WorkflowDelivery(ctx, projectID, originalID); !errors.Is(err, domain.BadArtifact) {
		t.Fatalf("modified checks were readable: %v", err)
	}
	t.Run("MCP digest mismatch", func(t *testing.T) {
		readStdio(nextToken, projectID, originalID, string(domain.BadArtifact))
	})
	for _, malformed := range []string{
		`{"argv":["printf","%s",""],"output":""}`,
		`{"argv":["printf","%s",""],"exit":null,"output":""}`,
		`{"argv":["printf","%s",""],"exit":0}`,
		`{"argv":["printf","%s",""],"exit":0,"output":null}`,
		`{"argv":["printf","%s",null],"exit":0,"output":""}`,
		`{"argv":["printf","%s",""],"exit":0,"output":"","unrecognized":true}`,
	} {
		exec(`UPDATE bean_v2_deliveries SET checks_json=jsonb_set($2::jsonb,'{1}',$3::jsonb)
			WHERE delivery_id=$1`, originalID, oldEvidence.Checks, malformed)
		if _, err := owner.WorkflowDelivery(ctx, projectID, originalID); !errors.Is(err, domain.BadArtifact) {
			t.Fatalf("corrupted check was readable: %s (%v)", malformed, err)
		}
	}
	exec(`UPDATE bean_v2_deliveries SET checks_json=$2 WHERE delivery_id=$1`, originalID, oldEvidence.Checks)
	exec(`UPDATE bean_v2_deliveries SET summary='changed without a new digest' WHERE delivery_id=$1`, originalID)
	if _, err := owner.WorkflowDelivery(ctx, projectID, originalID); !errors.Is(err, domain.BadArtifact) {
		t.Fatalf("modified evidence was readable: %v", err)
	}
	exec(`UPDATE bean_v2_deliveries SET patch_text='changed without a new digest' WHERE delivery_id=$1`, replacementID)
	if _, err := owner.WorkflowDelivery(ctx, projectID, replacementID); !errors.Is(err, domain.BadArtifact) {
		t.Fatalf("modified patch was readable: %v", err)
	}
}
