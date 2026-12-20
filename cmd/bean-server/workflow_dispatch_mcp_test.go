//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

const workflowDispatchToolName = "bean_dispatch_issue"

func workflowDispatchFrame(id, arguments string) string {
	return `{"jsonrpc":"2.0","id":` + strconv.Quote(id) + `,"method":"tools/call","params":{"name":"` +
		workflowDispatchToolName + `","arguments":` + arguments + `,"_meta":{"progressToken":"fixture"}}}`
}

// This V2 tool has its own discovery test; preserve the original assertion
// for every other tool and its relative order.
func withoutWorkflowDispatchTool(t *testing.T, data json.RawMessage) []byte {
	t.Helper()
	var list struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	kept := list.Tools[:0]
	for _, raw := range list.Tools {
		var def struct{ Name string }
		if err := json.Unmarshal(raw, &def); err != nil {
			t.Fatal(err)
		}
		if def.Name != workflowDispatchToolName {
			kept = append(kept, raw)
		}
	}
	list.Tools = kept
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestMCPWorkflowDispatchRejectsInvalidSelectorsLocally(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid tool input reached the control service: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	valid := `{"project_id":"proj_mcp_dispatch","revision":1,"digest":"` +
		strings.Repeat("a", 64) + `","issue_key":"prepare","idempotency_key":"first"}`
	frames := []string{mcpInitialize}
	for i, args := range []string{
		`{}`, `null`, `[]`,
		strings.Replace(valid, `"revision":1`, `"revision":"1"`, 1),
		strings.Replace(valid, `"revision":1`, `"revision":2147483648`, 1),
		strings.Replace(valid, `"revision":1`, `"REVISION":1`, 1),
		strings.Replace(valid, `"revision":1`, `"revision":null`, 1),
		strings.Replace(valid, `proj_mcp_dispatch`, `project/unsafe`, 1),
		strings.Replace(valid, `"prepare"`, `"prepare%2fx"`, 1),
		strings.Replace(valid, `,"idempotency_key":"first"`, "", 1),
		strings.TrimSuffix(valid, "}") + `,"project_id":"proj_other"}`,
		strings.TrimSuffix(valid, "}") + `,"idempotency_key":"second"}`,
		strings.TrimSuffix(valid, "}") + `,"approve":true}`,
	} {
		frames = append(frames, workflowDispatchFrame(strconv.Itoa(i), args))
	}
	other := strings.Replace(valid, "proj_mcp_dispatch", "proj_other", 1)
	for _, pair := range [][2]string{
		{`"arguments":`, `"arguments":` + other + `,"arguments":`},
		{`"params":`, `"params":{"name":"bean_dispatch_issue","arguments":` + other + `},"params":`},
		{`"name":`, `"name":"bean_delegate","name":`},
		{`"params":`, `"PARAMS":`},
		{`"arguments":`, `"Arguments":`},
	} {
		frame := workflowDispatchFrame(strconv.Itoa(len(frames)-1), valid)
		frames = append(frames, strings.Replace(frame, pair[0], pair[1], 1))
	}
	replies := runMCP(t, server.Listener.Addr().String(), "synthetic", frames...)
	if len(replies) != len(frames) {
		t.Fatalf("unexpected replies to malformed input: %+v", replies)
	}
	for i, reply := range replies[1:] {
		if string(reply.ID) != strconv.Quote(strconv.Itoa(i)) {
			t.Fatalf("unexpected reply ID: %s", reply.ID)
		}
		reply.check(t, string(domain.Invalid))
	}
}

func TestMCPWorkflowDispatchApprovedIssue(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const projectID = "proj_mcp_dispatch"
	const otherID = "proj_mcp_other"
	base := strings.Repeat("a", 40)
	for _, id := range []string{projectID, otherID} {
		if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: id, Name: id, InitialCommit: base}); err != nil {
			t.Fatal(err)
		}
	}
	draft, err := main.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Prepare the installation example", BaseCommit: base, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{
			{IssueKey: "prepare", Title: "Prepare", Role: "developer", WritePaths: []string{"docs/input.md"}},
			{IssueKey: "consume", Title: "Consume", Role: "developer", DependsOn: []string{"prepare"}, WritePaths: []string{"docs/result.md"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := domain.WorkflowRunRequest{
		Revision: draft.Revision, Digest: draft.Digest, IssueKey: "prepare", IdempotencyKey: "mcp-first",
	}
	call := func(addr, token, project string, r domain.WorkflowRunRequest, fault string) map[string]any {
		t.Helper()
		args, err := json.Marshal(struct {
			ProjectID string `json:"project_id"`
			domain.WorkflowRunRequest
		}{project, r})
		if err != nil {
			t.Fatal(err)
		}
		replies := runMCP(t, addr, token, mcpInitialize, workflowDispatchFrame("dispatch", string(args)))
		if len(replies) != 2 || string(replies[1].ID) != `"dispatch"` {
			t.Fatalf("unexpected dispatch frames: %+v", replies)
		}
		return replies[1].check(t, fault)
	}
	const listCall = `{"jsonrpc":"2.0","id":"list","method":"tools/list"}`
	replies := runMCP(t, f.addr, f.main, mcpInitialize, listCall)
	var list struct {
		Tools []struct {
			Name        string
			InputSchema struct {
				Required             []string
				AdditionalProperties bool
			}
		}
	}
	if len(replies) != 2 || json.Unmarshal(replies[1].Result, &list) != nil {
		t.Fatalf("invalid tool discovery reply: %+v", replies)
	}
	count := 0
	for _, def := range list.Tools {
		if def.Name != workflowDispatchToolName {
			continue
		}
		count++
		if def.InputSchema.AdditionalProperties || !reflect.DeepEqual(def.InputSchema.Required,
			[]string{"project_id", "revision", "digest", "issue_key", "idempotency_key"}) {
			t.Fatalf("unexpected dispatch tool contract: %+v", def)
		}
	}
	if count != 1 {
		t.Fatalf("expected one dispatch tool, got %d", count)
	}
	call(f.addr, f.main, projectID, request, string(domain.Stale))
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, draft.Revision, draft.Digest); err != nil {
		t.Fatal(err)
	}
	call(f.addr, "unrecognized-fixture", projectID, request, "unauthenticated")
	call(f.addr, f.main, otherID, request, string(domain.Stale))
	changed := request
	changed.Digest = domain.Hash(nil)
	call(f.addr, f.main, projectID, changed, string(domain.Stale))
	changed = request
	changed.IssueKey = "consume"
	call(f.addr, f.main, projectID, changed, string(domain.WrongState))

	// The real control service commits the receipt before the proxy drops
	// the first response; the caller, not the bridge, requests the replay.
	path := "/v2/projects/" + projectID + "/plans/1/issues/prepare/run-requests/mcp-first"
	loss := loseFirstReply(t, f.addr, func(candidate string) bool { return candidate == path })
	call(loss.addr, f.main, projectID, request, "no_reply")
	loss.mu.Lock()
	firstCount := len(loss.paths)
	loss.mu.Unlock()
	if firstCount != 1 {
		t.Fatalf("lost reply made %d successful upstream requests, want one", firstCount)
	}
	got := call(loss.addr, f.main, projectID, request, "")
	if got["project_id"] != projectID || got["plan_revision"] != float64(request.Revision) ||
		got["plan_digest"] != request.Digest || got["issue_key"] != request.IssueKey ||
		got["idempotency_key"] != request.IdempotencyKey || got["request_payload_sha256"] != request.PayloadDigest(projectID) ||
		got["attempt"] != float64(1) || got["kind"] != "execute" {
		t.Fatalf("dispatch mismatch: %+v", got)
	}
	var committed map[string]any
	loss.mu.Lock()
	replayedExactly := len(loss.paths) == 2 && loss.paths[0] == path && loss.paths[1] == path &&
		bytes.Equal(loss.bodies[0], loss.bodies[1]) && json.Unmarshal(loss.bodies[0], &committed) == nil
	loss.mu.Unlock()
	if !replayedExactly || !reflect.DeepEqual(got, committed) {
		t.Fatalf("MCP replay did not match the original committed receipt: %+v != %+v", got, committed)
	}
	changed = request
	changed.Digest = domain.Hash(nil)
	call(f.addr, f.main, projectID, changed, string(domain.KeyConflict))
	changed = request
	changed.IdempotencyKey = "second"
	call(f.addr, f.main, projectID, changed, string(domain.WrongState))

	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var runs, foreign int
	var runID, status string
	if err := conn.QueryRow(ctx, `SELECT count(*) FILTER (WHERE i.project_id=$1),
		count(*) FILTER (WHERE i.project_id=$2), min(r.run_id), min(r.status)
		FROM bean_v2_runs r JOIN bean_v2_issues i USING (issue_id)`, projectID, otherID).
		Scan(&runs, &foreign, &runID, &status); err != nil ||
		runs != 1 || foreign != 0 || runID != got["run_id"] || status != "queued" {
		t.Fatalf("expected a single queued Run matching the committed receipt: %d, %d, %q, %q (%v)", runs, foreign, runID, status, err)
	}
}
