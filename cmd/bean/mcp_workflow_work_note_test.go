//go:build linux || darwin

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

const workflowWorkNoteToolName = "bean_get_accepted_work_note"

func workflowWorkNoteFrame(args string) string {
	return `{"jsonrpc":"2.0","id":"work-note","method":"tools/call","params":{"name":"` + workflowWorkNoteToolName + `","arguments":` + args + `}}`
}

func TestRD03MCPAcceptedWorkNoteSelectors(t *testing.T) {
	const project, runID = "proj_fixture_work_note", "run_fixture_note"
	const body = "# Accepted work note\r\n\r\n 保留首尾空格 🧪  \r\n"
	delivery, noteID := (domain.WorkflowExecuteCompletion{RunID: runID, WorkNote: body}).EvidenceIDs()
	digest := domain.Hash([]byte("fixture accepted delivery"))
	want := domain.WorkflowWorkNote{
		ProjectID: project, DeliveryID: delivery, DeliveryDigest: digest, NoteID: noteID, RunID: runID,
		Body: body, BodySHA: domain.Hash([]byte(body)),
	}
	var calls atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v2/projects/"+project+"/deliveries/"+delivery+"/work-note" ||
			r.URL.RawQuery != "delivery_digest="+digest {
			t.Errorf("unexpected upstream selection: %s %s", r.Method, r.URL.RequestURI())
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(want)
	}))
	defer stub.Close()
	addr := strings.TrimPrefix(stub.URL, "http://")

	frames := []string{mcpInitialize, `{"jsonrpc":"2.0","id":"list","method":"tools/list"}`}
	for _, bad := range []string{
		`null`, `[]`, `{}`, `"selector"`,
		`{"project_id":"` + project + `","delivery_id":"` + delivery + `"}`,
		`{"project_id":"` + project + `","delivery_digest":"` + digest + `"}`,
		`{"delivery_id":"` + delivery + `","delivery_digest":"` + digest + `"}`,
		`{"project_id":"` + project + `","delivery_id":"` + delivery + `","delivery_digest":"` + digest + `","latest":true}`,
		`{"project_id":"` + project + `","project_id":"` + project + `","delivery_id":"` + delivery + `","delivery_digest":"` + digest + `"}`,
		`{"project_id":"` + project + `","delivery_id":"` + delivery + `","delivery_digest":"` + digest + `","delivery_digest":"` + digest + `"}`,
		`{"project_id":"` + project + `","delivery_id":"` + delivery + `","delivery_digest":null}`,
		`{"project_id":"` + project + `","delivery_id":"` + delivery + `","delivery_digest":123}`,
		`{"project_id":"` + project + `","delivery_id":"` + delivery + `","delivery_digest":"` + strings.ToUpper(digest) + `"}`,
		`{"project_id":"` + project + `","delivery_id":"` + delivery + `","delivery_digest":"` + strings.Repeat("f", 63) + `"}`,
		`{"project_id":"` + project + `","delivery_id":"` + delivery + `","delivery_digest":""}`,
		`{"project_id":"../` + project + `","delivery_id":"` + delivery + `","delivery_digest":"` + digest + `"}`,
		`{"project_id":"` + project + `","delivery_id":"../` + delivery + `","delivery_digest":"` + digest + `"}`,
	} {
		frames = append(frames, workflowWorkNoteFrame(bad))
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
		if tool.Name == workflowWorkNoteToolName {
			count++
			schema := tool.InputSchema
			if schema.Type != "object" || schema.AdditionalProperties ||
				!reflect.DeepEqual(schema.Required, []string{"project_id", "delivery_id", "delivery_digest"}) ||
				len(schema.Properties) != 3 || schema.Properties["project_id"].Type != "string" ||
				schema.Properties["delivery_id"].Type != "string" || schema.Properties["delivery_digest"].Type != "string" {
				t.Fatalf("invalid advertised schema: %+v", schema)
			}
		}
	}
	if count != 1 {
		t.Fatalf("advertised accepted work note read %d times", count)
	}
	for _, reply := range replies[2:] {
		reply.check(t, string(domain.Invalid))
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid selectors caused %d requests", calls.Load())
	}

	args := `{"project_id":"` + project + `","delivery_id":"` + delivery + `","delivery_digest":"` + digest + `"}`
	replies = runMCP(t, addr, "fixture-token", mcpInitialize, workflowWorkNoteFrame(args))
	if len(replies) != 2 {
		t.Fatalf("got %d frames, want 2", len(replies))
	}
	got := replies[1].check(t, "")
	rawWant, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]any
	if err := json.Unmarshal(rawWant, &expected); err != nil || !reflect.DeepEqual(got, expected) {
		t.Fatalf("accepted work note changed: got %+v, want %+v (%v)", got, expected, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected one exact request, got %d", calls.Load())
	}
}

func withoutWorkflowWorkNoteTool(t *testing.T, raw json.RawMessage) json.RawMessage {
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
		if header.Name != workflowWorkNoteToolName {
			out = append(out, item)
		}
	}
	encoded, err := json.Marshal(map[string]any{"tools": out})
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
