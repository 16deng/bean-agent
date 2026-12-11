//go:build linux || darwin

package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// Later V2 tools get their own discovery tests. This projection preserves the
// original handshake assertions for the other tools and their relative order.
func withoutWorkflowDraftTool(t *testing.T, raw json.RawMessage) []byte {
	t.Helper()
	var list struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	kept := list.Tools[:0]
	for _, data := range list.Tools {
		var def struct{ Name string }
		if err := json.Unmarshal(data, &def); err != nil {
			t.Fatal(err)
		}
		if def.Name != "bean_draft_plan" {
			kept = append(kept, data)
		}
	}
	list.Tools = kept
	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestMCPWorkflowDraftPlan(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	const id = "proj_mcp_plan"
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{
		ProjectID: id, InitialCommit: base, Name: "Draft fixture",
	}); err != nil {
		t.Fatal(err)
	}
	spec := domain.WorkflowPlanSpec{
		Goal: "给安装步骤补示例", BaseCommit: base, Acceptor: "owner",
		ChecksResolved: domain.WorkflowChecks{{"go", "test", "./..."}},
		Issues: []domain.WorkflowIssueSpec{
			{IssueKey: "docs", Title: "补示例", Role: "developer", WritePaths: []string{"docs/install.md"}},
		},
	}
	draftCall := func(project string, plan domain.WorkflowPlanSpec) string {
		t.Helper()
		args, err := json.Marshal(map[string]any{"project_id": project, "spec": plan})
		if err != nil {
			t.Fatal(err)
		}
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"bean_draft_plan","arguments":` + string(args) + `}}`
	}
	const listCall = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	const forcedApproval = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"bean_approve_plan","arguments":{}}}`
	const forcedStatus = `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"bean_draft_plan","arguments":{"project_id":"proj_mcp_plan","spec":{"status":"approved"}}}}`
	badPlan := spec
	badPlan.ChecksResolved = domain.WorkflowChecks{{""}}
	replies := runMCP(t, f.addr, f.main, mcpInitialize, listCall, draftCall(id, spec),
		forcedApproval, forcedStatus, draftCall("proj_missing", spec), draftCall(id, badPlan))
	if len(replies) != 7 {
		t.Fatalf("wrong number of MCP replies: %d", len(replies))
	}
	var discovery struct {
		Tools []struct {
			Name        string
			InputSchema struct {
				Required             []string
				AdditionalProperties bool
			}
		}
	}
	if err := json.Unmarshal(replies[1].Result, &discovery); err != nil {
		t.Fatal(err)
	}
	draftTools := 0
	for _, d := range discovery.Tools {
		if d.Name == "bean_draft_plan" {
			draftTools++
			if d.InputSchema.AdditionalProperties || !reflect.DeepEqual(d.InputSchema.Required, []string{"project_id", "spec"}) {
				t.Fatalf("unexpected draft options: %+v", d.InputSchema)
			}
		}
	}
	if draftTools != 1 {
		t.Fatalf("discovered %d draft tools", draftTools)
	}
	draftMap := replies[2].check(t, "")
	_, digest, err := spec.Freeze()
	if err != nil {
		t.Fatal(err)
	}
	if draftMap["project_id"] != id || draftMap["digest"] != digest || draftMap["status"] != "draft" ||
		draftMap["created_by"] != "main" || draftMap["revision"] != 1.0 || draftMap["approved_at"] != nil ||
		draftMap["approved_by"] != nil {
		t.Fatalf("not an exact unapproved plan draft: %+v", draftMap)
	}
	if replies[3].Error.Code != -32602 {
		t.Fatalf("unexpected approval tool result: %+v", replies[3])
	}
	replies[4].check(t, string(domain.Invalid))
	replies[5].check(t, string(domain.Missing))
	replies[6].check(t, string(domain.Invalid))
	runMCP(t, f.addr, "unrecognized-fixture", mcpInitialize, draftCall(id, spec))[1].check(t, "unauthenticated")
	read, err := owner.WorkflowPlan(ctx, id, 1)
	if err != nil || read.Digest != digest || read.Status != "draft" {
		t.Fatalf("stored draft readback: %+v (%v)", read, err)
	}
	if _, err := owner.Call(ctx, "POST", "/v1/threads/ledger/main", domain.MainHandoff{
		ExpectedEpoch: 1, Name: "new-fixture-main", Digest: domain.Hash([]byte("new-fixture-main-credential-9284")),
	}); err != nil {
		t.Fatal(err)
	}
	runMCP(t, f.addr, f.main, mcpInitialize, draftCall(id, spec))[1].check(t, "unauthenticated")
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var drafts, approved, issues, runs int
	if err := conn.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM bean_v2_plans WHERE project_id=$1 AND status='draft'),
		(SELECT count(*) FROM bean_v2_plans WHERE project_id=$1 AND status='approved'),
		(SELECT count(*) FROM bean_v2_issues WHERE project_id=$1),
		(SELECT count(*) FROM bean_v2_runs r JOIN bean_v2_issues i ON i.issue_id=r.issue_id WHERE i.project_id=$1)`, id).
		Scan(&drafts, &approved, &issues, &runs); err != nil || drafts != 1 || approved != 0 || issues != 0 || runs != 0 {
		t.Fatalf("expected one draft, zero approved/Issue/Run: %d, %d, %d, %d (%v)", drafts, approved, issues, runs, err)
	}
}
