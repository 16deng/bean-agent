package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestRD02WorkflowPlanHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	origin := "http://" + f.addr
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const projectID = "proj_fixture_workflow"
	const otherID = "proj_other_workflow"
	baseCommit := strings.Repeat("a", 40)
	for _, id := range []string{projectID, otherID} {
		if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: id, Name: id, InitialCommit: baseCommit}); err != nil {
			t.Fatal(err)
		}
	}
	envelope, err := owner.PairDevice(ctx, "fixture-worker", 300)
	if err != nil {
		t.Fatal(err)
	}
	pairing, err := client.NewPairing(origin)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := pairing.Redeem(ctx, envelope)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(httpClient.CloseIdleConnections)
	call := func(auth, method, path string, value any, status int) []byte {
		t.Helper()
		var body io.Reader
		if value != nil {
			data, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(data)
		}
		req, err := http.NewRequestWithContext(ctx, method, origin+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", auth)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		result, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s: status %d, want %d (%s, %v)", method, path, resp.StatusCode, status, result, err)
		}
		return result
	}
	ownerAuth, mainAuth, workerAuth := "Bearer "+f.owner, "Bearer "+f.main, "Device "+worker.Ticket
	plans := "/v2/projects/" + projectID + "/plans"
	planPath := plans + "/1"
	approvePath := planPath + "/approve"
	spec := domain.WorkflowPlanSpec{
		Goal: "Document the fixture workflow", BaseCommit: baseCommit, Acceptor: "owner", Reviewer: "reviewer",
		ChecksResolved: [][]string{{"go", "test", "./..."}},
		Issues: []domain.WorkflowIssueSpec{
			{IssueKey: "root", Title: "Prepare", Role: "developer", WritePaths: []string{"docs/setup.md"}},
			{IssueKey: "nested", ParentIssueKey: "root", Title: "Add notes", Role: "developer", WritePaths: []string{"docs/notes.md"}},
			{IssueKey: "after", Title: "Check result", Role: "developer", DependsOn: []string{"root"}, WritePaths: []string{"docs/verified.md"}},
		},
	}
	call(workerAuth, http.MethodPost, plans, spec, http.StatusForbidden)
	call(workerAuth, http.MethodGet, planPath, nil, http.StatusForbidden)
	call(mainAuth, http.MethodPost, approvePath, nil, http.StatusForbidden)
	call(workerAuth, http.MethodPost, approvePath, nil, http.StatusForbidden)
	call(ownerAuth, http.MethodGet, "/v1/plans/ledger/revisions/1", nil, http.StatusNotFound)
	call(mainAuth, http.MethodPost, plans, json.RawMessage(`{"goal":"Invalid check argument", "base_commit":"`+baseCommit+
		`", "acceptor":"owner", "checks_resolved":[["go",null]], "issues":[{"issue_key":"root", "title":"Prepare", "role":"developer"}]}`), http.StatusBadRequest)
	draft, err := main.DraftWorkflowPlan(ctx, projectID, spec)
	if err != nil || draft.ProjectID != projectID || draft.Revision != 1 || draft.Status != "draft" || draft.CreatedBy != "main" || !domain.ValidDigest(draft.Digest) {
		t.Fatalf("unexpected draft receipt: %+v (%v)", draft, err)
	}
	call(ownerAuth, http.MethodGet, "/v2/projects/"+otherID+"/plans/1", nil, http.StatusNotFound)
	call(ownerAuth, http.MethodGet, "/v1/plans/ledger/revisions/1", nil, http.StatusNotFound)
	call(ownerAuth, http.MethodPost, approvePath, map[string]string{"digest": "not-a-digest"}, http.StatusBadRequest)
	call(ownerAuth, http.MethodPost, approvePath, map[string]string{"digest": strings.Repeat("0", 64)}, http.StatusConflict)
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM bean_v2_issues WHERE project_id=$1`, projectID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unauthorized or stale approval materialized %d issues (%v)", count, err)
	}
	approval := map[string]string{"digest": draft.Digest}
	var approved domain.WorkflowPlan
	if err := json.Unmarshal(call(ownerAuth, http.MethodPost, approvePath, approval, http.StatusOK), &approved); err != nil ||
		approved.Digest != draft.Digest || approved.Status != "approved" || approved.ApprovedBy == nil || *approved.ApprovedBy != "owner" || approved.ApprovedAt == nil {
		t.Fatalf("unexpected approval receipt: %+v (%v)", approved, err)
	}
	readback, err := main.WorkflowPlan(ctx, projectID, draft.Revision)
	if err != nil || readback.Revision != approved.Revision || readback.Digest != approved.Digest || readback.Status != approved.Status {
		t.Fatalf("unexpected readback receipt: %+v (%v)", readback, err)
	}
	replayed, err := owner.ApproveWorkflowPlan(ctx, projectID, draft.Revision, draft.Digest)
	if err != nil || replayed.ApprovedAt == nil || !replayed.ApprovedAt.Equal(*approved.ApprovedAt) {
		t.Fatalf("unexpected replay receipt: %+v (%v)", replayed, err)
	}
	rows, err := conn.Query(ctx, `SELECT issue_key, COALESCE(parent_issue_key, ''), status
		FROM bean_v2_issues WHERE project_id=$1 AND plan_revision=1`, projectID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct{ parent, status string }{
		"root": {"", "ready"}, "nested": {"root", "ready"}, "after": {"", "pending"},
	}
	for rows.Next() {
		var key, parent, status string
		if err := rows.Scan(&key, &parent, &status); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if issue, ok := want[key]; !ok || issue.parent != parent || issue.status != status {
			rows.Close()
			t.Fatalf("unexpected materialized issue %q, parent %q, status %q", key, parent, status)
		}
		delete(want, key)
	}
	if err := rows.Err(); err != nil || len(want) != 0 {
		t.Fatalf("missing materialized issues %+v (%v)", want, err)
	}
}

func TestRD02WorkflowPlanHTTPUnicode(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const project = "proj_plan_unicode"
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: project, Name: project, InitialCommit: base}); err != nil {
		t.Fatal(err)
	}

	// Send the escapes verbatim. A typed Go string cannot represent a lone surrogate.
	httpClient := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(httpClient.CloseIdleConnections)
	post := func(token, body string, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+f.addr+"/v2/projects/"+project+"/plans", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		reply, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Errorf("POST plan: status %d, want %d (%s, %v)", resp.StatusCode, want, reply, err)
		}
		return reply
	}
	wire := `{"goal":"Goal \ufffd","base_commit":"` + base + `","acceptor":"owner",
		"checks_resolved":[["plan-check","\\ud800"]],
		"issues":[{"issue_key":"one","title":"Title \ud83d\ude80","role":"developer",
			"write_paths":["docs/\ud83d\ude80"],"checks_resolved":[["issue-check","世界"]]}]}`
	for _, tc := range []struct{ token, text, bad string }{
		{f.main, `\ufffd`, `\ud800`},
		{f.owner, `\\ud800`, `\udfff`},
		{f.main, `Title \ud83d\ude80`, `Title \ud83d\u0041`},
		{f.owner, `docs/\ud83d\ude80`, `docs/\ud800`},
		{f.main, "世界", `\ude80`},
		{f.owner, "世界", "\xff"},
		{f.main, `"role"`, `"extra":true,"role"`},
	} {
		post(tc.token, strings.Replace(wire, tc.text, tc.bad, 1), http.StatusBadRequest)
	}
	post(f.main, wire+" {}", http.StatusBadRequest)
	post(f.owner, wire+strings.Repeat(" ", 16384), http.StatusBadRequest)

	spec := domain.WorkflowPlanSpec{
		Goal: "Goal \ufffd", BaseCommit: base, Acceptor: "owner", ChecksResolved: [][]string{{"plan-check", `\ud800`}},
		Issues: []domain.WorkflowIssueSpec{{
			IssueKey: "one", Title: "Title 🚀", Role: "developer", WritePaths: []string{"docs/🚀"},
			ChecksResolved: [][]string{{"issue-check", "世界"}},
		}},
	}
	want, digest, err := spec.Freeze()
	if err != nil {
		t.Fatal(err)
	}
	var draft domain.WorkflowPlan
	if err := json.Unmarshal(post(f.main, wire, http.StatusCreated), &draft); err != nil ||
		draft.Revision != 1 || draft.Digest != digest || !reflect.DeepEqual(draft.Spec, want) {
		t.Fatalf("expected first draft with digest %s, got %+v (%v)", digest, draft, err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, project, 1, digest); err != nil {
		t.Fatal(err)
	}
	readback, err := main.WorkflowPlan(ctx, project, 1)
	if err != nil || readback.Status != "approved" || readback.Digest != digest || !reflect.DeepEqual(readback.Spec, want) {
		t.Fatalf("approved plan = %+v (%v)", readback, err)
	}
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var issue domain.WorkflowIssueSpec
	err = conn.QueryRow(ctx, `SELECT title, write_paths, checks_json FROM bean_v2_issues
		WHERE project_id=$1 AND plan_revision=1 AND issue_key='one'`, project).Scan(&issue.Title, &issue.WritePaths, &issue.ChecksResolved)
	if err != nil || issue.Title != want.Issues[0].Title || !reflect.DeepEqual(issue.WritePaths, want.Issues[0].WritePaths) ||
		!reflect.DeepEqual(issue.ChecksResolved, want.Issues[0].ChecksResolved) {
		t.Fatalf("materialized issue = %+v (%v)", issue, err)
	}
}
