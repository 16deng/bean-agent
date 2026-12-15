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

const workflowNoteSearchName = "bean_search_workflow_notes"

func workflowNoteSearchFrame(args string) string {
	return `{"jsonrpc":"2.0","id":"notes","method":"tools/call","params":{"name":"` + workflowNoteSearchName + `","arguments":` + args + `}}`
}

func TestRD03MCPWorkflowNoteSearchApproved(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const project, other = "proj_note_search_a", "proj_note_search_b"
	base := strings.Repeat("a", 40)
	for _, id := range []string{project, other} {
		if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: id, Name: id, InitialCommit: base}); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(id, alias string, version int, text string) domain.ProjectMarkdownReceipt {
		t.Helper()
		note := []byte(text)
		got, err := owner.PublishWorkflowNote(ctx, id, alias, domain.ProjectMarkdownSave{
			Expected: &version, Digest: domain.Hash(note), Content: note,
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	const sharedText = "# Shared fixture\n\n已批准安装步骤100%。\n"
	const unsharedText = "# Private fixture\n\n未批准替换内容。\n"
	var want []domain.ProjectMarkdownReceipt
	var issues []domain.WorkflowIssueSpec
	for i := 0; i <= domain.ProjectMarkdownPageSize; i++ {
		alias := fmt.Sprintf("note-%02d", i)
		note := publish(project, alias, 0, sharedText)
		reading := domain.KnowledgeRead{Hash: note.Digest, Text: sharedText}
		title, titleErr := reading.Layer("title", domain.MaxKnowledgeBytes)
		summary, summaryErr := reading.Layer("summary", domain.MaxKnowledgeBytes)
		if titleErr != nil || summaryErr != nil {
			t.Fatalf("layer fixture: %v, %v", titleErr, summaryErr)
		}
		want = append(want, note)
		issues = append(issues, domain.WorkflowIssueSpec{
			IssueKey: alias, Title: alias, Role: "editor",
			KnowledgeManifest: &domain.KnowledgeManifest{BudgetBytes: 256, Entries: []domain.KnowledgeEntry{{
				KnowledgeChoice: domain.KnowledgeChoice{ProjectMarkdownReceipt: note, Reason: "Fixture reference"},
				TitleHash:       title.LayerHash, SummaryHash: summary.LayerHash,
			}}},
		})
	}
	foreign := publish(other, want[0].Alias, 0, "# Other project\n\nForeign-only reference.\n")
	draft := func(id string, specs []domain.WorkflowIssueSpec) domain.WorkflowPlan {
		t.Helper()
		p, err := main.DraftWorkflowPlan(ctx, id, domain.WorkflowPlanSpec{Goal: "Read shared selectors", BaseCommit: base, Acceptor: "owner", Issues: specs})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	draftA := draft(project, issues)
	in := func(id string, q domain.ProjectMarkdownSearch) string {
		t.Helper()
		data, err := json.Marshal(struct {
			Project string `json:"project_id"`
			domain.ProjectMarkdownSearch
		}{id, q})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	call := func(token, args, code string) map[string]any {
		t.Helper()
		replies := runMCP(t, f.addr, token, mcpInitialize, workflowNoteSearchFrame(args))
		if len(replies) != 2 || string(replies[1].ID) != `"notes"` || replies[1].Error.Code != 0 {
			t.Fatalf("unexpected reply frames: %+v", replies)
		}
		return replies[1].check(t, code)
	}
	checkPage := func(token, id string, q domain.ProjectMarkdownSearch, entries []domain.ProjectMarkdownReceipt, cursor string) {
		t.Helper()
		if entries == nil {
			entries = []domain.ProjectMarkdownReceipt{}
		}
		got := call(token, in(id, q), "")
		raw, err := json.Marshal(domain.ProjectMarkdownIndex{Entries: entries, NextAfter: cursor})
		if err != nil {
			t.Fatal(err)
		}
		var expected map[string]any
		if err := json.Unmarshal(raw, &expected); err != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("selector response should contain only exact approved receipt(s) and optional cursor: got %+v, want %+v (%v)", got, expected, err)
		}
	}
	checkPage(f.main, project, domain.ProjectMarkdownSearch{}, nil, "")
	if _, err := owner.ApproveWorkflowPlan(ctx, project, draftA.Revision, draftA.Digest); err != nil {
		t.Fatal(err)
	}
	// The unshared newer version is deliberately different from the shared one.
	publish(project, want[0].Alias, 1, unsharedText)
	publish(project, "unshared-only", 0, unsharedText)
	conn, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	snapshot := func() [4]string {
		t.Helper()
		var rows [4]string
		err := conn.QueryRow(ctx, `SELECT
			(SELECT jsonb_agg(to_jsonb(n) ORDER BY project_id, alias, version)::text FROM bean_v2_notes n),
			(SELECT jsonb_agg(to_jsonb(s) ORDER BY project_id, alias, version)::text FROM bean_v2_shared_notes s),
			COALESCE((SELECT jsonb_agg(to_jsonb(r) ORDER BY id)::text FROM bean_v2_knowledge_reads r), '[]'),
			COALESCE((SELECT jsonb_agg(to_jsonb(w) ORDER BY run_id)::text FROM bean_v2_runs w), '[]')`).Scan(&rows[0], &rows[1], &rows[2], &rows[3])
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := snapshot()
	size := domain.ProjectMarkdownPageSize
	cursor := want[size-1].Alias
	checkPage(f.main, project, domain.ProjectMarkdownSearch{}, want[:size], cursor)
	q := domain.ProjectMarkdownSearch{Query: "已批准安装步骤100%"}
	checkPage(f.main, project, q, want[:size], cursor)
	q.After = cursor
	checkPage(f.main, project, q, want[size:], "")
	checkPage(f.main, project, domain.ProjectMarkdownSearch{Query: want[0].Alias}, want[:1], "")
	checkPage(f.main, project, domain.ProjectMarkdownSearch{Query: "未批准替换内容"}, nil, "")
	checkPage(f.main, other, domain.ProjectMarkdownSearch{Query: foreign.Alias}, nil, "")
	checkPage(f.main, project, domain.ProjectMarkdownSearch{Query: "Foreign-only reference"}, nil, "")
	call(f.main, in("proj_note_search_missing", domain.ProjectMarkdownSearch{}), string(domain.Missing))
	const next = "fixture-coordinator-note-search-next"
	if _, err := owner.Call(ctx, http.MethodPost, "/v1/threads/ledger/main", domain.MainHandoff{
		ExpectedEpoch: 1, Name: "next-fixture-main", Digest: domain.Hash([]byte(next)),
	}); err != nil {
		t.Fatal(err)
	}
	call(f.main, in(project, domain.ProjectMarkdownSearch{}), "unauthenticated")
	checkPage(next, project, domain.ProjectMarkdownSearch{Query: want[0].Alias}, want[:1], "")
	if got := snapshot(); got != before || got[2] != "[]" || got[3] != "[]" {
		t.Fatal("search changed notes, shares, budget charges, or Runs")
	}
}

func TestRD03MCPWorkflowNoteSearchSelectors(t *testing.T) {
	var calls atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/v2/projects/proj_fixture/notes" || len(q) != 2 ||
			q.Get("query") != "关键字 & 100%" || q.Get("after") != "note-1" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			// An already-seen alias is not a valid continuation.
			_, _ = fmt.Fprintf(w, `{"entries":[{"alias":"note-1","version":1,"sha256":%q}]}`, strings.Repeat("a", 64))
		} else {
			// A malformed response may not smuggle note content outside a receipt.
			_, _ = fmt.Fprintf(w, `{"entries":[{"alias":"note-2","version":1,"sha256":%q,"content":"not-a-receipt"}]}`, strings.Repeat("a", 64))
		}
	}))
	defer stub.Close()
	addr := strings.TrimPrefix(stub.URL, "http://")
	frames := []string{mcpInitialize, `{"jsonrpc":"2.0","id":"list","method":"tools/list"}`}
	for _, invalid := range []string{
		`null`, `[]`, `{}`, `{"query":"word"}`, `{"project_id":"../other"}`,
		`{"project_id":"proj_fixture","PROJECT_ID":"proj_other"}`,
		`{"project_id":"proj_other","project_id":"proj_fixture"}`,
		`{"project_id":"proj_fixture","query":"a","query":"b"}`,
		`{"project_id":"proj_fixture","query":null}`, `{"project_id":"proj_fixture","query":"\u0000"}`,
		`{"project_id":"proj_fixture","query":"` + strings.Repeat("字", 86) + `"}`,
		`{"project_id":"proj_fixture","after":"../note"}`,
		`{"project_id":"proj_fixture","after":1}`,
		`{"project_id":"proj_fixture","content":""}`,
	} {
		frames = append(frames, workflowNoteSearchFrame(invalid))
	}
	replies := runMCP(t, addr, "fixture-token", frames...)
	if len(replies) != len(frames) {
		t.Fatalf("got %d replies, want %d", len(replies), len(frames))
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
		if tool.Name == workflowNoteSearchName {
			count++
			schema := tool.InputSchema
			if schema.Type != "object" || schema.AdditionalProperties || !reflect.DeepEqual(schema.Required, []string{"project_id"}) ||
				len(schema.Properties) != 3 || schema.Properties["project_id"].Type != "string" ||
				schema.Properties["query"].Type != "string" || schema.Properties["after"].Type != "string" {
				t.Fatalf("incorrect search schema: %+v", schema)
			}
		}
	}
	if count != 1 {
		t.Fatalf("advertised V2 note search %d times", count)
	}
	for _, reply := range replies[2:] {
		reply.check(t, string(domain.Invalid))
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid selectors caused %d upstream requests", calls.Load())
	}
	valid := workflowNoteSearchFrame(`{"project_id":"proj_fixture","query":"关键字 & 100%","after":"note-1"}`)
	replies = runMCP(t, addr, "fixture-token", mcpInitialize, valid, valid)
	if len(replies) != 3 || calls.Load() != 2 {
		t.Fatalf("wrong frame or request count: %d replies, %d upstream requests", len(replies), calls.Load())
	}
	replies[1].check(t, "control_error")
	replies[2].check(t, "control_error")
}

func withoutWorkflowNoteSearchTool(t *testing.T, raw json.RawMessage) json.RawMessage {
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
		if header.Name != workflowNoteSearchName {
			out = append(out, item)
		}
	}
	encoded, err := json.Marshal(map[string]any{"tools": out})
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
