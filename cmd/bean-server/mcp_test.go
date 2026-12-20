//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestMCPStdioHandshake(t *testing.T) {
	replies := runMCP(t, "127.0.0.1:1", "synthetic",
		"{",
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		mcpInitialize,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"list","method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"bean_approve"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"bean_get_run","arguments":{"run_id":-1}}}`,
	)
	// Check the V2 search capability separately without relaxing the legacy tool list.
	if len(replies) > 3 {
		replies[3].Result = withoutWorkflowNoteSearchTool(t, replies[3].Result)
	}
	if len(replies) != 6 || replies[0].Error.Code != -32700 || replies[1].Error.Code != -32002 {
		t.Fatalf("unexpected reply frames: %+v", replies)
	}
	// The V2 draft capability is asserted in its own discovery test.
	replies[3].Result = withoutWorkflowDraftTool(t, replies[3].Result)
	if string(replies[2].ID) != `"init"` || !bytes.Contains(replies[2].Result, []byte(`"protocolVersion":"2024-11-05"`)) {
		t.Fatalf("unexpected initialization: %s", replies[2].Result)
	}
	replies[3].Result = withoutWorkflowDispatchTool(t, replies[3].Result)
	var list struct {
		Tools []struct {
			Name string
		}
	}
	// The V2 exact-plan capability is asserted in its own discovery test.
	replies[3].Result = withoutWorkflowPlanReadTool(t, replies[3].Result)
	// The V2 accepted work-note capability is asserted in its own discovery test.
	replies[3].Result = withoutWorkflowWorkNoteTool(t, replies[3].Result)
	if err := json.Unmarshal(replies[3].Result, &list); err != nil ||
		string(replies[3].ID) != `"list"` || len(list.Tools) != 6 ||
		list.Tools[0].Name != "bean_delegate" || list.Tools[1].Name != "bean_inbox" ||
		list.Tools[2].Name != "bean_get_run" || list.Tools[3].Name != "bean_events" ||
		list.Tools[4].Name != "bean_knowledge_search" || list.Tools[5].Name != "bean_get_delivery" {
		t.Fatalf("unexpected tool list: %s", replies[3].Result)
	}
	if replies[4].Error.Code != -32602 {
		t.Fatalf("unlisted tool returned: %+v", replies[4])
	}
	replies[5].check(t, string(domain.Invalid))
}

func TestMCPDispatchesOnlyApprovedPlan(t *testing.T) {
	f := codingProject(t)
	draft := f.call(f.main, "", "draft-code", "main")
	hash := draft["sha256"].(string)
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"bean_delegate","arguments":{"revision":1,"sha256":"` + hash + `","key":"mcp-coding"}}}`
	runMCP(t, f.addr, f.main, mcpInitialize, call)[1].check(t, string(domain.Unapproved))
	f.call(f.owner, "", "approve", "1", hash)
	runMCP(t, f.addr, f.worker, mcpInitialize, call)[1].check(t, string(domain.Denied))
	wrong := strings.Replace(call, hash, domain.Hash(nil), 1)
	runMCP(t, f.addr, f.main, mcpInitialize, wrong)[1].check(t, string(domain.Stale))
	first := runMCP(t, f.addr, f.main, mcpInitialize, call)[1].check(t, "")
	const getRun = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"bean_get_run","arguments":{"run_id":1}}}`
	replies := runMCP(t, f.addr, f.main, mcpInitialize, call,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"bean_inbox"}}`,
		getRun,
	)
	if first["run_id"] != 1.0 || first["run_state"] != "queued" || replies[1].check(t, "")["run_id"] != first["run_id"] {
		t.Fatalf("unexpected queue or replay result: %+v", first)
	}
	ids, ok := replies[2].check(t, "")["run_ids"].([]any)
	if !ok || len(ids) != 1 || ids[0] != 1.0 || replies[3].check(t, "")["run_state"] != "queued" {
		t.Fatalf("unexpected inbox or run: %+v", replies[2:])
	}
	runMCP(t, f.addr, f.worker, mcpInitialize, getRun)[1].check(t, string(domain.Denied))

	worker := client.Client{Addr: f.addr, Token: f.worker}
	var work domain.Work
	if err := worker.Value(t.Context(), "POST", "/v1/runs/1/claim", nil, &work); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.StartWork(t.Context(), work.Run, work.Attempt, work.InputHash); err != nil {
		t.Fatal(err)
	}
	fix := bytes.Replace(work.Input, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	if _, err := worker.Report(t.Context(), work.Run, work.Attempt, domain.Hash(fix), fix); err != nil {
		t.Fatal(err)
	}
	f.call(f.worker, "", "publish", "1")
	delivered := runMCP(t, f.addr, f.main, mcpInitialize, getRun)[1].check(t, "")
	if delivered["run_id"] != first["run_id"] || delivered["thread_id"] != first["thread_id"] ||
		delivered["write_state"] != "written" || delivered["candidate_sha256"] != domain.Hash(fix) ||
		delivered["actual_file"] != base64.StdEncoding.EncodeToString(fix) {
		t.Fatalf("unexpected delivery: %+v", delivered)
	}
}

func TestMCPEventsResumeAfterRestart(t *testing.T) {
	f := titleProject(t)
	const privateComment = "synthetic comment text excluded from the event feed"
	eventFrame := func(cursor string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"bean_events","arguments":{"after":` + strconv.Quote(cursor) + `}}}`
	}
	type wirePage struct {
		Thread    string `json:"thread_id"`
		NextAfter int64  `json:"next_after,string"`
		More      bool   `json:"more_events"`
		Events    []struct {
			Seq  int64  `json:"seq,string"`
			Kind string `json:"kind"`
			Run  int64  `json:"run_id"`
		} `json:"events"`
	}
	pageAfter := func(cursor string) wirePage {
		t.Helper()
		reply := runMCP(t, f.addr, f.main, mcpInitialize, eventFrame(cursor))[1]
		if bytes.Contains(reply.Result, []byte(privateComment)) {
			t.Fatal("event read disclosed comment text")
		}
		raw, err := json.Marshal(reply.check(t, ""))
		if err != nil {
			t.Fatal(err)
		}
		var page wirePage
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	f.call(f.owner, "", "comment", privateComment)
	first := pageAfter("0")
	if first.Thread != domain.Thread || len(first.Events) != 1 || first.Events[0].Kind != "comment" ||
		first.Events[0].Seq != first.NextAfter || first.More {
		t.Fatalf("unexpected first page: %+v", first)
	}
	f.stop()
	f.start()
	f.call(f.owner, "", "comment", privateComment)
	second := pageAfter(strconv.FormatInt(first.NextAfter, 10))
	if len(second.Events) != 1 || second.Events[0].Kind != "comment" || second.Events[0].Seq != first.NextAfter+1 ||
		second.NextAfter != second.Events[0].Seq || second.More {
		t.Fatalf("unexpected resumed page: %+v", second)
	}
	cursor := strconv.FormatInt(second.NextAfter, 10)
	end := pageAfter(cursor)
	if end.Events == nil || len(end.Events) != 0 || end.NextAfter != second.NextAfter || end.More {
		t.Fatalf("unexpected final page: %+v", end)
	}
	runMCP(t, f.addr, f.worker, mcpInitialize, eventFrame(cursor))[1].check(t, string(domain.Denied))
	for _, bad := range []string{"", "-1", "9223372036854775808"} {
		runMCP(t, f.addr, f.main, mcpInitialize, eventFrame(bad))[1].check(t, string(domain.Invalid))
	}
	hash := plan(t, f, true)
	f.call(f.main, "", "delegate", "1", hash)
	f.call(f.worker, "", "fixture-worker", "1")
	page := pageAfter(cursor)
	for _, event := range page.Events {
		if event.Kind == "delivered" && event.Run == 1 {
			return
		}
	}
	t.Fatalf("missing delivered event for Run 1: %+v", page)
}

func TestMCPEventsPreservesLargeCursor(t *testing.T) {
	const large = "9007199254740993"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/threads/ledger/events" {
			t.Errorf("unexpected event request: %s", r.RequestURI)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Query().Get("after") {
		case "9007199254740992":
			_, _ = io.WriteString(w, `{"thread_id":"ledger","watermark":`+large+`,"next_after":`+large+
				`,"more_events":false,"events":[{"seq":`+large+`,"kind":"delivered","run_id":1}]}`)
		case large:
			_, _ = io.WriteString(w, `{"thread_id":"ledger","watermark":`+large+`,"next_after":`+large+`,"more_events":false,"events":[]}`)
		default:
			t.Errorf("unexpected event cursor: %s", r.RequestURI)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	read := func(after string) map[string]any {
		t.Helper()
		eventFrame := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"bean_events","arguments":{"after":` + strconv.Quote(after) + `}}}`
		return runMCP(t, server.Listener.Addr().String(), "synthetic", mcpInitialize, eventFrame)[1].check(t, "")
	}
	page := read("9007199254740992")
	events, ok := page["events"].([]any)
	if page["next_after"] != large || page["watermark"] != large || !ok || len(events) != 1 ||
		events[0].(map[string]any)["seq"] != large {
		t.Fatalf("lost precision in event positions: %+v", page)
	}
	tail := read(page["next_after"].(string))
	if tail["next_after"] != large || len(tail["events"].([]any)) != 0 {
		t.Fatalf("unexpected events after exact continuation: %+v", tail)
	}
}

func TestMCPWorkflowDeliveryRejectsInvalidSelectorsLocally(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("malformed delivery tool input reached the control service: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	frames := []string{mcpInitialize}
	for _, arguments := range []string{
		`{}`,
		`{"project_id":"proj_fixture"}`,
		`{"delivery_id":"delivery-fixture"}`,
		`{"project_id":"proj_fixture","delivery_id":3}`,
		`{"project_id":"proj_fixture","delivery_id":"delivery-fixture","accept":true}`,
		`{"project_id":"proj_fixture","delivery_id":"delivery/other"}`,
		`{"project_id":"project/other","delivery_id":"delivery-fixture"}`,
	} {
		id := strconv.Itoa(len(frames))
		frames = append(frames, `{"jsonrpc":"2.0","id":`+id+`,"method":"tools/call","params":{"name":"bean_get_delivery","arguments":`+arguments+`}}`)
	}
	replies := runMCP(t, server.Listener.Addr().String(), "synthetic", frames...)
	if len(replies) != len(frames) {
		t.Fatalf("expected %d replies, got %d", len(frames), len(replies))
	}
	for _, reply := range replies[1:] {
		reply.check(t, string(domain.Invalid))
	}
}

const mcpInitialize = `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

type mcpReply struct {
	ID     json.RawMessage
	Result json.RawMessage
	Error  struct {
		Code int
	}
}

func runMCP(t *testing.T, addr, token string, frames ...string) []mcpReply {
	t.Helper()
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), prog, "mcp")
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + addr, "BEAN_TOKEN=" + token}
	cmd.Stdin = strings.NewReader(strings.Join(frames, "\n") + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bean mcp: %v: %s", err, stderr.String())
	}
	decoder := json.NewDecoder(bytes.NewReader(out))
	var replies []mcpReply
	for {
		var reply mcpReply
		err := decoder.Decode(&reply)
		if err == io.EOF {
			return replies
		}
		if err != nil {
			t.Fatal(err)
		}
		replies = append(replies, reply)
	}
}

func (reply mcpReply) check(t *testing.T, code string) map[string]any {
	t.Helper()
	var result struct {
		Content []struct{ Type, Text string }
		IsError bool
	}
	if err := json.Unmarshal(reply.Result, &result); err != nil || len(result.Content) != 1 ||
		result.Content[0].Type != "text" || result.IsError != (code != "") {
		t.Fatalf("unexpected tool response: %s", reply.Result)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].Text), &body); err != nil || (code != "" && body["error"] != code) {
		t.Fatalf("want error %q, got %s", code, result.Content[0].Text)
	}
	return body
}
