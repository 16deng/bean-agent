//go:build linux || darwin

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func workflowPlanReadFrame(args string) string {
	return `{"jsonrpc":"2.0","id":"plan","method":"tools/call","params":{"name":"bean_get_plan","arguments":` + args + `}}`
}

func workflowPlanReadInput(project string, revision int) string {
	return fmt.Sprintf(`{"project_id":%q,"revision":%d}`, project, revision)
}

func TestRD03MCPPlanReadHistory(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const project = "proj_fixture_plan_a"
	const other = "proj_fixture_plan_b"
	base := strings.Repeat("a", 40)
	for _, id := range []string{project, other} {
		if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: id, Name: id, InitialCommit: base}); err != nil {
			t.Fatal(err)
		}
	}
	draft := func(id, goal string) domain.WorkflowPlan {
		t.Helper()
		plan, err := main.DraftWorkflowPlan(ctx, id, domain.WorkflowPlanSpec{
			Goal: goal, BaseCommit: base, Acceptor: "owner", Reviewer: "reviewer",
			ChecksResolved: [][]string{{"go", "test", "./..."}},
			Issues: []domain.WorkflowIssueSpec{
				{IssueKey: "docs", Title: "Write docs", Role: "editor", WritePaths: []string{"docs/install.md"}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	approve := func(plan domain.WorkflowPlan) domain.WorkflowPlan {
		t.Helper()
		approved, err := owner.ApproveWorkflowPlan(ctx, plan.ProjectID, plan.Revision, plan.Digest)
		if err != nil {
			t.Fatal(err)
		}
		return approved
	}
	read := func(token, input, errorCode string) map[string]any {
		t.Helper()
		replies := runMCP(t, f.addr, token, mcpInitialize, workflowPlanReadFrame(input))
		if len(replies) != 2 || string(replies[1].ID) != `"plan"` || replies[1].Error.Code != 0 {
			t.Fatalf("unexpected tool replies: %+v", replies)
		}
		return replies[1].check(t, errorCode)
	}
	assertPlan := func(token string, want domain.WorkflowPlan) {
		t.Helper()
		got := read(token, workflowPlanReadInput(want.ProjectID, want.Revision), "")
		expected, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		var expectedMap map[string]any
		if err := json.Unmarshal(expected, &expectedMap); err != nil || !reflect.DeepEqual(got, expectedMap) {
			t.Fatalf("plan changed: got %+v, want %+v (%v)", got, expectedMap, err)
		}
	}
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	snapshot := func() [3]string {
		t.Helper()
		var a [3]string
		if err := conn.QueryRow(ctx, `SELECT
			(SELECT jsonb_agg(to_jsonb(p) ORDER BY project_id, revision)::text FROM bean_v2_plans p),
			COALESCE((SELECT jsonb_agg(to_jsonb(i) ORDER BY issue_id)::text FROM bean_v2_issues i),'[]'),
			COALESCE((SELECT jsonb_agg(to_jsonb(r) ORDER BY run_id)::text FROM bean_v2_runs r),'[]')`).Scan(&a[0], &a[1], &a[2]); err != nil {
			t.Fatal(err)
		}
		return a
	}
	first := draft(project, "原始安装说明")
	before := snapshot()
	assertPlan(f.main, first)
	if got := snapshot(); got != before || got[1] != "[]" || got[2] != "[]" {
		t.Fatal("reading a draft changed workflow rows")
	}
	first = approve(first)
	assertPlan(f.main, first)
	second := approve(draft(project, "第二版安装说明"))
	otherPlan := draft(other, "独立项目")
	first.Status = "superseded"
	before = snapshot()
	assertPlan(f.main, first)
	assertPlan(f.main, second)
	assertPlan(f.main, otherPlan)
	read(f.main, workflowPlanReadInput(other, second.Revision), string(domain.Missing))
	read(f.main, workflowPlanReadInput(project, second.Revision+1), string(domain.Missing))
	read(f.main, workflowPlanReadInput("proj_unknown_plan", first.Revision), string(domain.Missing))

	const nextToken = "fixture-coordinator-plan-read-next"
	if _, err := owner.Call(ctx, http.MethodPost, "/v1/threads/ledger/main", domain.MainHandoff{
		ExpectedEpoch: 1, Name: "next-fixture-main", Digest: domain.Hash([]byte(nextToken)),
	}); err != nil {
		t.Fatal(err)
	}
	read(f.main, workflowPlanReadInput(project, first.Revision), "unauthenticated")
	read("invalid-fixture-plan-token", workflowPlanReadInput(project, first.Revision), "unauthenticated")
	assertPlan(nextToken, first)
	if got := snapshot(); got != before || got[2] != "[]" {
		t.Fatal("history or credential reads changed workflow rows")
	}
}

func TestRD03MCPPlanReadSelectors(t *testing.T) {
	var calls atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/v2/projects/proj_fixture_plan/plans/2" {
			t.Errorf("unexpected upstream selection: %s %s", r.Method, r.URL.RequestURI())
		}
		// Deliberately wrong revision with a valid frozen digest.
		spec, digest, err := (domain.WorkflowPlanSpec{
			Goal: "Fixture", BaseCommit: strings.Repeat("a", 40), Acceptor: "owner",
			Issues: []domain.WorkflowIssueSpec{{IssueKey: "docs", Title: "Docs", Role: "editor"}},
		}).Freeze()
		if err != nil {
			t.Errorf("fixture freeze: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"project_id": "proj_fixture_plan", "revision": 1, "digest": digest, "spec": spec,
			"status": "draft", "created_by": "main", "created_at": "2026-12-11T12:00:00Z",
			"approved_by": nil, "approved_at": nil,
		})
	}))
	defer stub.Close()
	addr := strings.TrimPrefix(stub.URL, "http://")
	frames := []string{mcpInitialize, `{"jsonrpc":"2.0","id":"list","method":"tools/list"}`}
	for _, bad := range []string{
		`null`, `[]`, `{}`, `{"project_id":"proj_fixture_plan"}`, `{"revision":2}`,
		`{"project_id":"proj_fixture_plan","revision":null}`,
		`{"project_id":"proj_fixture_plan","revision":0}`,
		`{"project_id":"proj_fixture_plan","revision":2147483648}`,
		`{"project_id":"proj_fixture_plan","revision":2.0}`,
		`{"project_id":"proj_fixture_plan","revision":"2"}`,
		`{"project_id":"../proj_fixture_plan","revision":2}`,
		`{"project_id":"proj_fixture_plan","revision":2,"REVISION":3}`,
		`{"project_id":"proj_fixture_plan","revision":1,"revision":2}`,
		`{"project_id":"proj_fixture_other","project_id":"proj_fixture_plan","revision":2}`,
		`{"project_id":"proj_fixture_plan","revision":2,"latest":true}`,
	} {
		frames = append(frames, workflowPlanReadFrame(bad))
	}
	replies := runMCP(t, addr, "fixture-token", frames...)
	if len(replies) != len(frames) {
		t.Fatalf("got %d frames, want %d", len(replies), len(frames))
	}
	var list struct {
		Tools []struct {
			Name        string
			InputSchema struct {
				Type                 string
				Required             []string
				Properties           map[string]struct{ Type string }
				AdditionalProperties bool
			}
		}
	}
	if err := json.Unmarshal(replies[1].Result, &list); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, tool := range list.Tools {
		if tool.Name == "bean_get_plan" {
			count++
			schema := tool.InputSchema
			if schema.Type != "object" || schema.AdditionalProperties || !reflect.DeepEqual(schema.Required, []string{"project_id", "revision"}) ||
				len(schema.Properties) != 2 || schema.Properties["project_id"].Type != "string" || schema.Properties["revision"].Type != "integer" {
				t.Fatalf("invalid advertised schema: %+v", schema)
			}
		}
	}
	if count != 1 {
		t.Fatalf("advertised plan read %d times", count)
	}
	for _, reply := range replies[2:] {
		reply.check(t, string(domain.Invalid))
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid selectors caused %d requests", calls.Load())
	}
	replies = runMCP(t, addr, "fixture-token", mcpInitialize, workflowPlanReadFrame(workflowPlanReadInput("proj_fixture_plan", 2)))
	if len(replies) != 2 {
		t.Fatalf("got %d frames, want 2", len(replies))
	}
	replies[1].check(t, "control_error")
	if calls.Load() != 1 {
		t.Fatalf("expected one exact request, got %d", calls.Load())
	}
}

func withoutWorkflowPlanReadTool(t *testing.T, raw json.RawMessage) json.RawMessage {
	t.Helper()
	var list struct{ Tools []json.RawMessage }
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	out := list.Tools[:0]
	for _, item := range list.Tools {
		var header struct{ Name string }
		if err := json.Unmarshal(item, &header); err != nil {
			t.Fatal(err)
		}
		if header.Name != "bean_get_plan" {
			out = append(out, item)
		}
	}
	encoded, err := json.Marshal(map[string]any{"tools": out})
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
