//go:build linux || darwin

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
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
		Goal: "给安装步骤补示例 \ufffd 🚀", BaseCommit: base, Acceptor: "owner",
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
	// Match the HTTP Unicode cases using original JSON text, before Go can replace it.
	draft := strings.Replace(draftCall(id, spec), "🚀", `\ud83d\ude80`, 1)
	frames := []string{mcpInitialize}
	for _, invalid := range []string{`\ud800`, `\udfff`, "\xff"} {
		frames = append(frames, strings.Replace(draft, "\ufffd", invalid, 1))
	}
	rejected := runMCP(t, f.addr, f.main, frames...)
	if len(rejected) != len(frames) {
		t.Fatalf("expected %d MCP replies, got %d", len(frames), len(rejected))
	}
	for _, reply := range rejected[1:] {
		reply.check(t, string(domain.Invalid))
	}
	requireWorkflowDrafts(t, f.dsn, id, 0)
	replies := runMCP(t, f.addr, f.main, mcpInitialize, listCall, draft,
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
	if err != nil || read.Digest != digest || read.Status != "draft" || read.Spec.Goal != spec.Goal {
		t.Fatalf("stored draft readback: %+v (%v)", read, err)
	}
	t.Run("lost reply after commit does not redraft", func(t *testing.T) {
		const lossID = "proj_mcp_plan_loss"
		ctx := t.Context()
		if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{
			ProjectID: lossID, InitialCommit: base, Name: "Lost draft reply fixture",
		}); err != nil {
			t.Fatal(err)
		}
		dest := &url.URL{Scheme: "http", Host: f.addr}
		proxy := httputil.NewSingleHostReverseProxy(dest)
		drop := errors.New("test discarded committed draft response")
		var requests atomic.Int32
		var discarded atomic.Bool
		// The real control endpoint returns Created only after its transaction commits.
		// Drop that response before the stdio client receives any HTTP headers.
		proxy.ModifyResponse = func(res *http.Response) error {
			if res.StatusCode == http.StatusCreated && discarded.CompareAndSwap(false, true) {
				return drop
			}
			return nil
		}
		proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, drop) {
				panic(http.ErrAbortHandler)
			}
			http.Error(w, "test proxy failed", http.StatusBadGateway)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if r.Method != http.MethodPost || r.URL.Path != "/v2/projects/"+lossID+"/plans" {
				http.Error(w, "unexpected test request", http.StatusBadRequest)
				return
			}
			proxy.ServeHTTP(w, r)
		}))
		defer server.Close()
		replies := runMCP(t, server.Listener.Addr().String(), f.main, mcpInitialize, draftCall(lossID, spec))
		if len(replies) != 2 || string(replies[1].ID) != "2" {
			t.Fatalf("unexpected reply frames for the draft request: %+v", replies)
		}
		replies[1].check(t, "no_reply")
		if requests.Load() != 1 || !discarded.Load() {
			t.Fatalf("expected one POST and a discarded committed response, got %d (discarded=%t)", requests.Load(), discarded.Load())
		}
		read, err := owner.WorkflowPlan(ctx, lossID, 1)
		if err != nil || read.ProjectID != lossID || read.Revision != 1 || read.Digest != digest ||
			read.Status != "draft" || read.CreatedBy != "main" || read.ApprovedAt != nil || read.ApprovedBy != nil {
			t.Fatalf("owner could not recover the exact unapproved draft: %+v (%v)", read, err)
		}
		requireWorkflowDrafts(t, f.dsn, lossID, 1)
	})
	if _, err := owner.Call(ctx, "POST", "/v1/threads/ledger/main", domain.MainHandoff{
		ExpectedEpoch: 1, Name: "new-fixture-main", Digest: domain.Hash([]byte("new-fixture-main-credential-9284")),
	}); err != nil {
		t.Fatal(err)
	}
	runMCP(t, f.addr, f.main, mcpInitialize, draftCall(id, spec))[1].check(t, "unauthenticated")
	requireWorkflowDrafts(t, f.dsn, id, 1)
}

func requireWorkflowDrafts(t *testing.T, dsn, id string, want int) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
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
		Scan(&drafts, &approved, &issues, &runs); err != nil || drafts != want || approved != 0 || issues != 0 || runs != 0 {
		t.Fatalf("expected %d drafts, zero approved/Issue/Run: %d, %d, %d, %d (%v)", want, drafts, approved, issues, runs, err)
	}
}
