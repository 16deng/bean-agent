package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestRD02WorkflowCompletionHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	root, base := makeGitRepo(t, "completion-http", "", true)
	write := func(name, content string) {
		t.Helper()
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("docs/guide.txt", "old text\n")
	write("outside.txt", "original bytes\n")
	runGit(t, root, "add", "--", "docs", "outside.txt")
	runGit(t, root, "commit", "-m", "fixture inputs")
	base = runGit(t, root, "rev-parse", "HEAD")
	patch := func(staged bool) string {
		t.Helper()
		args := []string{"-C", root, "diff", "--binary", "--no-ext-diff", "-M"}
		if staged {
			args = append(args, "--cached")
		}
		result, err := exec.CommandContext(ctx, "git", args...).Output()
		if err != nil || len(result) == 0 {
			t.Fatalf("fixture patch: %v", err)
		}
		return string(result)
	}
	write("docs/guide.txt", "new text\n")
	approvedPatch := patch(false)
	write("outside.txt", "new outside bytes\n")
	outsidePatch := patch(false)
	write("outside.txt", "original bytes\n")
	runGit(t, root, "mv", "--", "outside.txt", "docs/moved.txt")
	renamePatch := patch(true)
	runGit(t, root, "mv", "--", "docs/moved.txt", "outside.txt")

	const projectID = "project-completion-http"
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: projectID, Name: projectID, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}
	plan, err := main.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Update only the guide", BaseCommit: base, Acceptor: "owner", Reviewer: "reviewer",
		Issues: []domain.WorkflowIssueSpec{{
			IssueKey: "guide", Title: "Guide update", Role: "developer", WritePaths: []string{"docs"},
			ChecksResolved: [][]string{{"git", "diff", "--check"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
		t.Fatal(err)
	}
	run, err := owner.DelegateWorkflowRun(ctx, projectID, domain.WorkflowRunRequest{
		Revision: plan.Revision, Digest: plan.Digest, IssueKey: "guide", IdempotencyKey: "queue-guide",
	})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := owner.PairDevice(ctx, "completion-http-device", 300)
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := client.NewPairing("http://" + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	device, err := pairing.Redeem(ctx, envelope)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := client.NewDeviceClient("http://"+f.addr, device.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	req := domain.WorkflowExecuteCompletion{
		ProjectID: projectID, IssueID: run.IssueID, RunID: run.RunID, Attempt: run.Attempt,
		PlanRevision: plan.Revision, PlanDigest: plan.Digest, CompletionKey: "finish-guide",
		WorkflowDeliveryEvidence: domain.WorkflowDeliveryEvidence{
			PatchText: approvedPatch, Summary: "Updated the guide",
			Checks: []domain.WorkflowCheckResult{{Argv: []string{"git", "diff", "--check"}, Output: ""}},
		},
		WorkNote: "Fixture notes.\n",
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/completion-requests/%s", req.ProjectID, req.RunID, req.Attempt, req.CompletionKey)
	expect := func(c client.Client, want error) {
		t.Helper()
		if _, err := c.Call(ctx, http.MethodPut, path, req); !errors.Is(err, want) {
			t.Fatalf("credential rejection: got %v, want %v", err, want)
		}
	}
	expect(owner, domain.Denied)
	expect(main, domain.Denied)
	if _, err := worker.CompleteWorkflowExecute(ctx, req); err != domain.Denied {
		t.Fatalf("unassigned run accepted a completion: %v", err)
	}

	// The existing HTTP dispatch and Device pairing are real. Stage the
	// assignment directly because the isolated Harness start route is separate.
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `UPDATE bean_v2_runs SET status='running', worker_device=$2, harness='fixture-linux' WHERE run_id=$1`,
		run.RunID, device.Device+":"+device.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE bean_v2_issues SET status='running' WHERE issue_id=$1`, run.IssueID); err != nil {
		t.Fatal(err)
	}
	for _, diff := range []string{outsidePatch, renamePatch} {
		forbidden := req
		forbidden.PatchText = diff
		if _, err := worker.CompleteWorkflowExecute(ctx, forbidden); err != domain.Denied {
			t.Fatalf("out-of-scope Git patch: %v", err)
		}
	}
	malformed := req
	malformed.PatchText = "plain text is not a patch"
	if _, err := worker.CompleteWorkflowExecute(ctx, malformed); err != domain.BadArtifact {
		t.Fatalf("malformed Git patch: %v", err)
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	sendRaw := func(raw string) int {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://"+f.addr+path, strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Device "+device.Ticket)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if status := sendRaw(string(body[:len(body)-1]) + `,"patch_text":""}`); status != http.StatusBadRequest {
		t.Fatalf("ambiguous patch body: HTTP %d", status)
	}
	// This raw JSON fits the network limit but its canonical form must not.
	amplified := strings.Replace(string(body), `"output":""`,
		`"output":"`+strings.Repeat("<", domain.MaxWorkflowCompletionJSON/4)+`"`, 1)
	if status := sendRaw(amplified); status != http.StatusBadRequest {
		t.Fatalf("canonical JSON exceeds the completion budget: HTTP %d", status)
	}
	var deliveries, notes int
	if err := conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM bean_v2_deliveries), (SELECT count(*) FROM bean_v2_work_notes)`).
		Scan(&deliveries, &notes); err != nil || deliveries != 0 || notes != 0 {
		t.Fatalf("invalid completions wrote evidence: %d/%d (%v)", deliveries, notes, err)
	}
	// Exercise the largest canonical request and the larger Delivery readback.
	req.Checks[0].Output = strings.Repeat("x", domain.MaxWorkflowCompletionJSON-len(body)-1)
	body, err = json.Marshal(req)
	if err != nil || len(body)+1 != domain.MaxWorkflowCompletionJSON {
		t.Fatalf("boundary completion JSON: %d bytes (%v)", len(body)+1, err)
	}
	// Discard the first successful reply before the worker can record it.
	if status := sendRaw(string(body)); status != http.StatusOK {
		t.Fatalf("first completion returned HTTP %d", status)
	}
	var receipts [4]domain.WorkflowCompletionReceipt
	var failures [4]error
	var group sync.WaitGroup
	for i := range receipts {
		group.Go(func() { receipts[i], failures[i] = worker.CompleteWorkflowExecute(ctx, req) })
	}
	group.Wait()
	for i, receipt := range receipts {
		if failures[i] != nil || receipt != receipts[0] || receipt.DeliveryID == "" || receipt.WorkNoteID == "" {
			t.Fatalf("HTTP completion %d: %+v (%v)", i, receipt, failures[i])
		}
	}
	f.stop()
	f.worker = strings.Repeat("l", 40)
	f.start()
	worker, err = client.NewDeviceClient("http://"+f.addr, device.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	owner.Addr = f.addr
	expect(client.Client{Addr: f.addr, Token: f.worker}, domain.Denied)
	retried, err := worker.CompleteWorkflowExecute(ctx, req)
	if err != nil || retried != receipts[0] {
		t.Fatalf("receipt after restart: %+v (%v)", retried, err)
	}
	changed := req
	changed.WorkNote = strings.Repeat("x", len(req.WorkNote))
	if _, err := worker.CompleteWorkflowExecute(ctx, changed); err != domain.KeyConflict {
		t.Fatalf("changed work note reused the completion key: %v", err)
	}
	delivery, err := owner.WorkflowDelivery(ctx, projectID, retried.DeliveryID)
	if err != nil || delivery.PatchText != approvedPatch || delivery.DeliveryDigest != retried.DeliveryDigest ||
		!delivery.Current || delivery.IssueStatus != "in_review" || len(delivery.Checks) != 1 ||
		delivery.Checks[0].Output != req.Checks[0].Output {
		t.Fatalf("failed to read exact boundary evidence (%v)", err)
	}
	rawDelivery, err := json.Marshal(delivery)
	if err != nil || len(rawDelivery)+1 <= domain.MaxWorkflowCompletionJSON || len(rawDelivery)+1 > domain.MaxWorkflowDeliveryJSON {
		t.Fatalf("expected Delivery JSON to exceed the request budget and fit the read budget, got %d bytes (%v)", len(rawDelivery)+1, err)
	}
	var note string
	if err := conn.QueryRow(ctx, `SELECT (SELECT count(*) FROM bean_v2_deliveries), count(*), min(body) FROM bean_v2_work_notes`).
		Scan(&deliveries, &notes, &note); err != nil || deliveries != 1 || notes != 1 || note != req.WorkNote {
		t.Fatalf("HTTP completion persisted %d/%d rows and note %q (%v)", deliveries, notes, note, err)
	}
}
