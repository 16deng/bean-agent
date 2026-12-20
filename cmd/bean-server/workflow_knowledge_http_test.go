package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestRD02WorkflowKnowledgeHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const (
		projectID = "knowledge-http"
		otherID   = "other-knowledge-http"
		title     = "# 承認済み 🚀\r\n"
		summary   = "Exact synopsis first line\r\nSecond line\r\n"
		content   = title + "\r\n" + summary + "\r\nPrivate detail beyond the selected layer and budget.\r\n"
		budget    = len(content) + len(summary) + 2*len(title)
	)
	head := strings.Repeat("a", 40)
	for _, id := range []string{projectID, otherID} {
		if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: id, Name: id, InitialCommit: head}); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(body string, version int) domain.ProjectMarkdownReceipt {
		t.Helper()
		note, err := owner.PublishWorkflowNote(ctx, projectID, "guide", domain.ProjectMarkdownSave{
			Expected: &version, Digest: domain.Hash([]byte(body)), Content: []byte(body),
		})
		if err != nil {
			t.Fatal(err)
		}
		return note
	}
	note := publish(content, 0)
	plan, err := main.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Use the approved guide", BaseCommit: head, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{{IssueKey: "guide", Title: "Guide", Role: "developer",
			KnowledgeManifest: &domain.KnowledgeManifest{BudgetBytes: budget, Entries: []domain.KnowledgeEntry{{
				KnowledgeChoice: domain.KnowledgeChoice{ProjectMarkdownReceipt: note, Reason: "Use the approved version"},
				TitleHash:       domain.Hash([]byte(title)), SummaryHash: domain.Hash([]byte(summary)),
			}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
		t.Fatal(err)
	}
	run, err := owner.DelegateWorkflowRun(ctx, projectID, domain.WorkflowRunRequest{
		Revision: plan.Revision, Digest: plan.Digest, IssueKey: "guide", IdempotencyKey: "knowledge-http-run",
	})
	if err != nil {
		t.Fatal(err)
	}
	newer := publish("Published later and outside the manifest.", 1)
	pairing, err := client.NewPairing("http://" + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	pair := func(name string) domain.DeviceSession {
		t.Helper()
		envelope, err := owner.PairDevice(ctx, name, 300)
		if err != nil {
			t.Fatal(err)
		}
		session, err := pairing.Redeem(ctx, envelope)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	session := pair("knowledge-worker")
	otherDevice := pair("other-knowledge-worker")
	worker, err := client.NewDeviceClient("http://"+f.addr, session.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	request := domain.WorkflowKnowledgeRequest{
		ProjectID: projectID, PlanRevision: plan.Revision, PlanDigest: plan.Digest, IssueID: run.IssueID,
		RunID: run.RunID, Attempt: run.Attempt, Note: note, Level: "title",
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/knowledge-reads", projectID, run.RunID, run.Attempt)
	encode := func(req domain.WorkflowKnowledgeRequest) string {
		t.Helper()
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	deviceAuth := "Device " + session.Ticket
	send := func(path, raw string, status int, auth ...string) map[string]json.RawMessage {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+f.addr+path, strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		for _, header := range auth {
			r.Header.Add("Authorization", header)
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var reply map[string]json.RawMessage
		if err := json.NewDecoder(res.Body).Decode(&reply); err != nil || res.StatusCode != status ||
			res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("knowledge HTTP %d, cache=%q, decode=%v, want %d JSON no-store", res.StatusCode, res.Header.Get("Cache-Control"), err, status)
		}
		return reply
	}
	reject := func(path, raw string, status int, fault domain.Fault, auth ...string) {
		t.Helper()
		reply := send(path, raw, status, auth...)
		var got domain.Fault
		if len(reply) != 1 || json.Unmarshal(reply["error"], &got) != nil || got != fault {
			t.Fatalf("HTTP %d returned unexpected fault or disclosed fields: %v", status, got)
		}
	}

	body := encode(request)
	reject(path, body, http.StatusUnauthorized, "unauthenticated")
	reject(path, body, http.StatusUnauthorized, "unauthenticated", deviceAuth, deviceAuth)
	reject(path, body, http.StatusUnauthorized, domain.InvalidDeviceTicket, "Device "+strings.Repeat("e", 64))
	reject(path, body, http.StatusForbidden, domain.Denied, "Bearer "+f.owner)
	reject(path, body, http.StatusForbidden, domain.Denied, "Bearer "+f.main)
	if got, err := worker.ReadWorkflowKnowledgeLayer(ctx, request); err != domain.Denied || got != (domain.WorkflowKnowledgeLayer{}) {
		t.Fatalf("queued Run disclosed knowledge: %+v (%v)", got, err)
	}

	// Dispatch and pairing are real HTTP operations. Stage the admitted attempt
	// because Worker claim and start have their own contracts.
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `UPDATE bean_v2_runs SET status='running', worker_device=$2, harness='fixture-linux' WHERE run_id=$1`,
		run.RunID, session.Device+":"+session.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE bean_v2_issues SET status='running' WHERE issue_id=$1`, run.IssueID); err != nil {
		t.Fatal(err)
	}
	reject(path, body, http.StatusForbidden, domain.Denied, "Device "+otherDevice.Ticket)
	reject(strings.Replace(path, projectID, otherID, 1), body, http.StatusBadRequest, domain.Invalid, deviceAuth)
	reject(strings.Replace(path, run.RunID, "different-run", 1), body, http.StatusBadRequest, domain.Invalid, deviceAuth)
	reject(strings.Replace(path, "/attempts/1/", "/attempts/01/", 1), body, http.StatusBadRequest, domain.Invalid, deviceAuth)
	for _, raw := range []string{
		"null", "{}", body + " {}", body[:len(body)-1] + `,"extra":true}`,
		strings.Replace(body, `"attempt":1`, `"attempt":1,"attempt":1`, 1),
		strings.Replace(body, `"version":1`, `"version":1,"version":1`, 1),
		strings.Replace(body, `"version":1`, `"version":1,"extra":true`, 1),
		strings.Replace(body, `"version":1,`, "", 1),
		strings.Replace(body, `"version":1`, `"version":null`, 1),
	} {
		reject(path, raw, http.StatusBadRequest, domain.Invalid, deviceAuth)
	}
	changed := request
	changed.ProjectID = otherID
	reject(strings.Replace(path, projectID, otherID, 1), encode(changed), http.StatusNotFound, domain.Missing, deviceAuth)
	changed = request
	changed.Note = newer
	reject(path, encode(changed), http.StatusNotFound, domain.Missing, deviceAuth)
	changed = request
	changed.PlanDigest = strings.Repeat("e", 64)
	reject(path, encode(changed), http.StatusConflict, domain.Stale, deviceAuth)
	var rows, used int
	checkCharges := func(wantRows, wantBytes int) {
		t.Helper()
		if err := conn.QueryRow(ctx, `SELECT count(*),COALESCE(sum(bytes_read),0) FROM bean_v2_knowledge_reads WHERE run_id=$1`, request.RunID).
			Scan(&rows, &used); err != nil || rows != wantRows || used != wantBytes {
			t.Fatalf("knowledge charges %d rows, %d bytes (%v), want %d rows and %d bytes", rows, used, err, wantRows, wantBytes)
		}
	}
	checkCharges(0, 0)

	changed = request
	changed.Level = "full"
	full, err := worker.ReadWorkflowKnowledgeLayer(ctx, changed)
	if err != nil || full.WorkflowKnowledgeRequest != changed || full.Text != content || full.Bytes != len(content) || full.LayerHash != note.Digest {
		t.Fatalf("full read: %+v (%v)", full, err)
	}
	changed.Level = "summary"
	reply := send(path, encode(changed), http.StatusOK, deviceAuth)
	var gotSummary []byte
	if json.Unmarshal(reply["content"], &gotSummary) != nil || string(gotSummary) != summary {
		t.Fatal("summary reply did not preserve the selected bytes")
	}
	changed.Level = "full"
	reject(path, encode(changed), http.StatusConflict, domain.KnowledgeBudget, deviceAuth)
	checkCharges(2, len(content)+len(summary))
	const readers = 8
	var results [readers]domain.WorkflowKnowledgeLayer
	var failures [readers]error
	var group sync.WaitGroup
	start := make(chan struct{})
	for i := range results {
		group.Go(func() {
			<-start
			results[i], failures[i] = worker.ReadWorkflowKnowledgeLayer(ctx, request)
		})
	}
	close(start)
	group.Wait()
	granted := 0
	for i, result := range results {
		switch failures[i] {
		case nil:
			granted++
			if result.WorkflowKnowledgeRequest != request || result.Text != title || result.Bytes != len(title) || result.LayerHash != domain.Hash([]byte(title)) {
				t.Fatalf("concurrent read %d returned an incorrect layer: %+v", i, result)
			}
		case domain.KnowledgeBudget:
			if result != (domain.WorkflowKnowledgeLayer{}) {
				t.Fatalf("concurrent read %d disclosed content over budget", i)
			}
		default:
			t.Fatalf("concurrent read %d: %v", i, failures[i])
		}
	}
	if granted != 2 {
		t.Fatalf("expected two granted repeated reads, got %d", granted)
	}
	checkCharges(4, budget)

	f.stop()
	f.worker = strings.Repeat("l", 40)
	f.start()
	reject(path, body, http.StatusForbidden, domain.Denied, "Bearer "+f.worker)
	reject(path, body, http.StatusConflict, domain.KnowledgeBudget, deviceAuth)
	checkCharges(4, budget)
}
