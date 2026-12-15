package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRD02WorkflowCombinationAcceptanceHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const projectID = "combination-http"
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: projectID, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}
	plan, err := owner.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Accept the exact verified combination", BaseCommit: base, Acceptor: "main", Reviewer: "reviewer",
		Issues: []domain.WorkflowIssueSpec{{IssueKey: "prepare", Title: "Prepare", Role: "developer"}},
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
	run, err := owner.DelegateWorkflowRun(ctx, projectID, domain.WorkflowRunRequest{
		Revision: plan.Revision, Digest: plan.Digest, IssueKey: "prepare", IdempotencyKey: "execute",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Prepare one reviewed artifact in the fixture. Record and final sign-off
	// still use the actual Store transaction and the HTTP endpoint respectively.
	frozen := domain.WorkflowDeliveryEvidence{Summary: "Fixture patch", Checks: []domain.WorkflowCheckResult{}}
	patchSHA, deliveryDigest, err := frozen.Digests()
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE bean_v2_runs SET status='completed', worker_device='executor:'||repeat('a',64) WHERE run_id=$1`, run.RunID)
	exec(`INSERT INTO bean_v2_deliveries(delivery_id,run_id,issue_id,attempt,completion_key,payload_sha256,
		patch_text,patch_sha256,checks_json,summary,delivery_digest) VALUES ('fixture-delivery',$1,$2,$3,'finish',$4,'',$5,'[]',$6,$4)`,
		run.RunID, run.IssueID, run.Attempt, deliveryDigest, patchSHA, frozen.Summary)
	exec(`INSERT INTO bean_v2_runs(run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,status,worker_device,
		target_delivery_id,target_delivery_sha256) VALUES ('fixture-review',$1,2,'review','review',$2,'completed','reviewer:'||repeat('b',64),'fixture-delivery',$2)`,
		run.IssueID, deliveryDigest)
	exec(`UPDATE bean_v2_deliveries SET review_run_id='fixture-review',review_verdict='approved' WHERE delivery_id='fixture-delivery'`)
	exec(`UPDATE bean_v2_issues SET current_delivery_id='fixture-delivery',status='awaiting_accept' WHERE issue_id=$1`, run.IssueID)
	store := &postgres.Store{Pool: pool}
	record, err := store.RecordWorkflowCombination(ctx, "owner", domain.WorkflowCombinationEvidence{
		ProjectID: projectID, PlanRevision: plan.Revision, PlanDigest: plan.Digest, BaseCommit: base,
		Sources:   []domain.WorkflowCombinationSource{{IssueID: run.IssueID, DeliveryID: "fixture-delivery", DeliveryDigest: deliveryDigest, ReviewRunID: "fixture-review"}},
		PatchText: "", CombinedPatchSHA256: patchSHA, Checks: []domain.WorkflowCheckResult{},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := domain.WorkflowCombinationAcceptRequest{
		ProjectID: projectID, PlanRevision: plan.Revision, PlanDigest: plan.Digest,
		CombinedPatchSHA256: record.CombinedPatchSHA256, EvidenceDigest: record.EvidenceDigest,
	}
	if _, err := main.AcceptWorkflowCombination(ctx, request); !errors.Is(err, domain.Denied) {
		t.Fatalf("main must not sign the combined result: %v", err)
	}
	wrong := request
	wrong.CombinedPatchSHA256 = strings.Repeat("b", 64)
	if _, err := owner.AcceptWorkflowCombination(ctx, wrong); !errors.Is(err, domain.Stale) {
		t.Fatalf("wrong patch digest: %v", err)
	}
	path := "/v2/projects/" + projectID + "/plans/" + strconv.Itoa(plan.Revision) + "/combination-evidence/" + record.EvidenceDigest + "/accept"
	body := `{"plan_digest":"` + plan.Digest + `","combined_patch_sha256":"` + patchSHA + `"}`
	for _, bad := range []string{body[:len(body)-1] + `,"plan_digest":"` + plan.Digest + `"}`, `{"plan_digest":null,"combined_patch_sha256":"` + patchSHA + `"}`} {
		if _, err := owner.Call(ctx, http.MethodPost, path, json.RawMessage(bad)); !errors.Is(err, domain.Invalid) {
			t.Fatalf("invalid signature body: %v", err)
		}
	}
	pairing, err := client.NewPairing("http://" + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	code, err := owner.PairDevice(ctx, "fixture-signing-device", 300)
	if err != nil {
		t.Fatal(err)
	}
	device, err := pairing.Redeem(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+f.addr+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Device "+device.Ticket)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("paired Device status %d", response.StatusCode)
	}
	first, err := owner.AcceptWorkflowCombination(ctx, request)
	if err != nil || first.WorkflowCombinationAcceptRequest != request || first.AcceptedBy != "owner" || first.AcceptedAt.IsZero() {
		t.Fatalf("incorrect acceptance: %+v (%v)", first, err)
	}
	f.stop()
	f.start()
	owner.Addr = f.addr
	if replay, err := owner.AcceptWorkflowCombination(ctx, request); err != nil || replay != first {
		t.Fatalf("replay after restart: %+v (%v)", replay, err)
	}
}
