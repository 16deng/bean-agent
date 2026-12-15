package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestRD02WorkflowAcceptanceHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const project = "project-accept"
	const other = "project-other"
	base := strings.Repeat("a", 40)
	for _, id := range []string{project, other} {
		if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: id, Name: id, InitialCommit: base}); err != nil {
			t.Fatal(err)
		}
	}
	spec := domain.WorkflowPlanSpec{Goal: "Update the fixture", BaseCommit: base, Acceptor: "owner", Reviewer: "reviewer",
		Issues: []domain.WorkflowIssueSpec{
			{IssueKey: "alpha", Title: "First issue", Role: "dev"},
			{IssueKey: "beta", Title: "Second issue", Role: "dev"},
			{IssueKey: "downstream", Title: "Needs both", Role: "dev", DependsOn: []string{"alpha", "beta"}},
		}}
	makePlan := func() domain.WorkflowPlan {
		t.Helper()
		plan, err := main.DraftWorkflowPlan(ctx, project, spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.ApproveWorkflowPlan(ctx, project, plan.Revision, plan.Digest); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	plan := makePlan()
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	issueID := func(key string) string {
		t.Helper()
		var id string
		if err := conn.QueryRow(ctx, `SELECT issue_id FROM bean_v2_issues WHERE project_id=$1 AND plan_revision=$2 AND issue_key=$3`,
			project, plan.Revision, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	generation := strings.Repeat("b", 64)
	seed := func(issue, delivery string, attempt int) string {
		t.Helper()
		evidence := domain.WorkflowDeliveryEvidence{Summary: "Fixture " + delivery, Checks: []domain.WorkflowCheckResult{}}
		patch, digest, err := evidence.Digests()
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO bean_v2_runs (run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,worker_device,status)
			VALUES ($1,$2,$3,'execute',$1,$4,$5,'completed')`, "run-"+delivery, issue, attempt, digest, "worker:"+generation)
		exec(`INSERT INTO bean_v2_deliveries (delivery_id,run_id,issue_id,attempt,completion_key,payload_sha256,
			patch_text,patch_sha256,checks_json,summary,delivery_digest) VALUES ($1,$2,$3,$4,$1,$5,'',$6,'[]',$7,$5)`,
			delivery, "run-"+delivery, issue, attempt, digest, patch, evidence.Summary)
		exec(`UPDATE bean_v2_issues SET current_delivery_id=$2,status='awaiting_accept' WHERE issue_id=$1`, issue, delivery)
		return digest
	}
	review := func(issue, delivery, digest string, attempt int, device string) {
		t.Helper()
		run := "review-" + delivery
		exec(`INSERT INTO bean_v2_runs (run_id,issue_id,attempt,kind,idempotency_key,request_payload_sha256,
			worker_device,target_delivery_id,target_delivery_sha256,status)
			VALUES ($1,$2,$3,'review',$1,$4,$5,$6,$4,'completed')`, run, issue, attempt, digest, device, delivery)
		exec(`UPDATE bean_v2_deliveries SET review_run_id=$2,review_verdict='approved' WHERE delivery_id=$1`, delivery, run)
	}
	expectError := func(c client.Client, projectID, delivery, digest string, want error) {
		t.Helper()
		if _, err := c.AcceptWorkflowDelivery(ctx, projectID, delivery, digest); !errors.Is(err, want) {
			t.Fatalf("accept %s: got %v, want %v", delivery, err, want)
		}
	}
	alpha := issueID("alpha")
	a1 := seed(alpha, "a1", 1)
	review(alpha, "a1", a1, 2, "reviewer:"+generation)
	a2 := seed(alpha, "a2", 3)
	exec(`UPDATE bean_v2_issues SET status='in_review' WHERE issue_id=$1`, alpha)
	expectError(owner, project, "a1", a1, domain.Stale)
	expectError(owner, project, "a2", a1, domain.Stale)
	expectError(owner, other, "a2", a2, domain.Missing)
	expectError(main, project, "a2", a2, domain.Denied)
	current, err := owner.WorkflowDelivery(ctx, project, "a2")
	if err != nil || !current.Current || current.IssueStatus != "in_review" || current.AcceptedAt != nil {
		t.Fatalf("rejected sign-off changed the replacement: %+v (%v)", current, err)
	}
	expectError(owner, project, "a2", a2, domain.WrongState)
	exec(`UPDATE bean_v2_issues SET status='awaiting_accept' WHERE issue_id=$1`, alpha)
	expectError(owner, project, "a2", a2, domain.ReviewRequired)
	review(alpha, "a2", a2, 4, "worker:"+strings.Repeat("c", 64))
	expectError(owner, project, "a2", a2, domain.ReviewRequired)
	exec(`UPDATE bean_v2_runs SET worker_device=$1,status='running' WHERE run_id='review-a2'`, "reviewer:"+generation)
	expectError(owner, project, "a2", a2, domain.ReviewRequired)
	exec(`UPDATE bean_v2_runs SET status='completed' WHERE run_id='review-a2'`)
	exec(`UPDATE bean_v2_deliveries SET summary='modified' WHERE delivery_id='a2'`)
	expectError(owner, project, "a2", a2, domain.BadArtifact)
	exec(`UPDATE bean_v2_deliveries SET summary='Fixture a2' WHERE delivery_id='a2'`)

	path := "/v2/projects/" + project + "/deliveries/a2/accept"
	for _, body := range []string{
		`{"delivery_digest":"` + a1 + `","delivery_digest":"` + a2 + `"}`,
		`{"delivery_digest":"` + a2 + `","delivery_digest":"` + a2 + `"}`,
		`{"delivery_digest":null}`,
		`{"delivery_digest":"` + a2 + `","other":true}`,
	} {
		if _, err := owner.Call(ctx, http.MethodPost, path, json.RawMessage(body)); !errors.Is(err, domain.Invalid) {
			t.Fatalf("ambiguous sign-off: got %v, want %v", err, domain.Invalid)
		}
	}
	current, err = owner.WorkflowDelivery(ctx, project, "a2")
	if err != nil || current.AcceptedAt != nil || current.IssueStatus != "awaiting_accept" {
		t.Fatalf("invalid request changed the pending delivery: %+v (%v)", current, err)
	}

	pairing, err := client.NewPairing("http://" + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := owner.PairDevice(ctx, "fixture-device", 300)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := pairing.Redeem(ctx, envelope)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+f.addr+path,
		bytes.NewBufferString(`{"delivery_digest":"`+a2+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Device "+worker.Ticket)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var denied struct{ Error domain.Fault }
	if err := json.NewDecoder(res.Body).Decode(&denied); err != nil || res.StatusCode != http.StatusForbidden || denied.Error != domain.Denied {
		t.Fatalf("device acceptance: HTTP %d, %v (%v)", res.StatusCode, denied.Error, err)
	}

	var receipts [4]domain.WorkflowAcceptanceReceipt
	var failures [4]error
	var group sync.WaitGroup
	for i := range receipts {
		group.Go(func() { receipts[i], failures[i] = owner.AcceptWorkflowDelivery(ctx, project, "a2", a2) })
	}
	group.Wait()
	for i, receipt := range receipts {
		if failures[i] != nil || receipt != receipts[0] || receipt.PlanDigest != plan.Digest || receipt.IssueID != alpha ||
			receipt.RunID != "run-a2" || receipt.Attempt != 3 || receipt.AcceptedBy != "owner" || receipt.AcceptedAt.IsZero() {
			t.Fatalf("concurrent receipt %d: %+v (%v)", i, receipt, failures[i])
		}
	}
	dispatch := domain.WorkflowRunRequest{Revision: plan.Revision, Digest: plan.Digest, IssueKey: "downstream", IdempotencyKey: "next"}
	if _, err := main.DelegateWorkflowRun(ctx, project, dispatch); !errors.Is(err, domain.WrongState) {
		t.Fatalf("one dependency should remain blocked: %v", err)
	}
	beta := issueID("beta")
	b1 := seed(beta, "b1", 1)
	review(beta, "b1", b1, 2, "reviewer:"+generation)
	if _, err := owner.AcceptWorkflowDelivery(ctx, project, "b1", b1); err != nil {
		t.Fatal(err)
	}
	run, err := main.DelegateWorkflowRun(ctx, project, dispatch)
	if err != nil || len(run.UpstreamDeliveries) != 2 || run.UpstreamDeliveries[0].Digest != a2 ||
		run.UpstreamDeliveries[1].Digest != b1 {
		t.Fatalf("dependency pins: %+v (%v)", run, err)
	}

	spec.Acceptor, spec.Reviewer = "main", ""
	plan = makePlan()
	expectError(owner, project, "a2", a2, domain.Stale)
	c1 := seed(issueID("alpha"), "c1", 1)
	accepted, err := main.AcceptWorkflowDelivery(ctx, project, "c1", c1)
	if err != nil || accepted.AcceptedBy != "main" {
		t.Fatalf("explicit main authority: %+v (%v)", accepted, err)
	}
	retry, err := owner.AcceptWorkflowDelivery(ctx, project, "c1", c1)
	if err != nil || retry != accepted {
		t.Fatalf("owner retry changed the original receipt: %+v (%v)", retry, err)
	}
	d1 := seed(issueID("beta"), "d1", 1)
	accepted, err = owner.AcceptWorkflowDelivery(ctx, project, "d1", d1)
	if err != nil || accepted.AcceptedBy != "owner" {
		t.Fatalf("owner retains acceptance authority: %+v (%v)", accepted, err)
	}
}
