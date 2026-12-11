package client

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func workflowKnowledgeRequestFixture() domain.WorkflowKnowledgeRequest {
	return domain.WorkflowKnowledgeRequest{
		ProjectID: "fixture-project", PlanRevision: 2, PlanDigest: strings.Repeat("a", 64),
		IssueID: "fixture-issue", RunID: "fixture-run", Attempt: 3, Level: "title",
		Note: domain.ProjectMarkdownReceipt{Alias: "guide", Version: 1, Digest: strings.Repeat("b", 64)},
	}
}

func TestDeviceWorkflowKnowledgeChecksExactReply(t *testing.T) {
	request := workflowKnowledgeRequestFixture()
	const text = "# 手引き 🚀\r\n"
	digest := domain.Hash([]byte(text))
	ticket := strings.Repeat("c", 64)
	valid, err := json.Marshal(struct {
		domain.WorkflowKnowledgeRequest
		LayerHash string `json:"layer_sha256"`
		Bytes     int    `json:"bytes"`
		Content   []byte `json:"content"`
	}{request, digest, len(text), []byte(text)})
	if err != nil {
		t.Fatal(err)
	}
	validContent := base64.StdEncoding.EncodeToString([]byte(text))
	invalidText := strings.NewReplacer(validContent, "/w==", digest, domain.Hash([]byte{0xff}),
		`"bytes":`+strconv.Itoa(len(text)), `"bytes":1`).Replace(string(valid))
	for _, test := range []struct {
		name, old, replacement string
	}{
		{name: "exact"},
		{"different project", `"fixture-project"`, `"different-project"`},
		{"different plan revision", `"plan_revision":2`, `"plan_revision":3`},
		{"different plan digest", request.PlanDigest, request.Note.Digest},
		{"different Issue", request.IssueID, "different-issue"},
		{"different Run", request.RunID, "different-run"},
		{"different attempt", `"attempt":3`, `"attempt":4`},
		{"different note alias", `"alias":"guide"`, `"alias":"other"`},
		{"different note version", `"version":1`, `"version":2`},
		{"different note digest", request.Note.Digest, request.PlanDigest},
		{"different level", `"level":"title"`, `"level":"full"`},
		{"different layer digest", digest, request.Note.Digest},
		{"different byte count", `"bytes":`, `"bytes":1`},
		{"different bytes", validContent, "Y2hhbmdlZA=="},
		{"null bytes", `"` + validContent + `"`, `null`},
		{"invalid base64", validContent, "*"},
		{"noncanonical base64", validContent, validContent + `\n`},
		{"invalid UTF-8 content", string(valid), invalidText},
		{"invalid UTF-8 JSON", "fixture-project", "fixture-\xff"},
		{"duplicate field", `"level":"title"`, `"level":"title","level":"title"`},
		{"duplicate note field", `"version":1`, `"version":1,"version":1`},
		{"unknown note field", `"version":1`, `"version":1,"extra":true`},
		{"missing note field", `"version":1,`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := string(valid)
			if test.old != "" {
				response = strings.Replace(response, test.old, test.replacement, 1)
				if response == string(valid) {
					t.Fatal("reply mutation did not change the fixture")
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var sent domain.WorkflowKnowledgeRequest
				if r.Method != http.MethodPost || r.URL.Path != "/v2/projects/fixture-project/runs/fixture-run/attempts/3/knowledge-reads" ||
					r.Header.Get("Authorization") != "Device "+ticket || json.NewDecoder(r.Body).Decode(&sent) != nil || sent != request {
					t.Error("incorrect request route, credential or body")
				}
				_, _ = io.WriteString(w, response)
			}))
			t.Cleanup(server.Close)
			device, err := NewDeviceClient(server.URL, ticket)
			if err != nil {
				t.Fatal(err)
			}
			got, err := device.ReadWorkflowKnowledgeLayer(t.Context(), request)
			if test.old == "" {
				if err != nil || got.WorkflowKnowledgeRequest != request || got.Text != text || got.Bytes != len(text) || got.LayerHash != digest {
					t.Fatalf("exact reply: %+v (%v)", got, err)
				}
			} else if err != invalidReply || got != (domain.WorkflowKnowledgeLayer{}) {
				t.Fatalf("accepted an inexact reply: %+v (%v)", got, err)
			}
		})
	}
}

func TestDeviceWorkflowKnowledgeSendsOnceAfterLostReply(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(server.Close)
	device, err := NewDeviceClient(server.URL, strings.Repeat("c", 64))
	if err != nil {
		t.Fatal(err)
	}
	got, err := device.ReadWorkflowKnowledgeLayer(t.Context(), workflowKnowledgeRequestFixture())
	if err != ErrNoReply || got != (domain.WorkflowKnowledgeLayer{}) || calls.Load() != 1 {
		t.Fatalf("lost knowledge reply returned %+v after %d sends (%v)", got, calls.Load(), err)
	}
}

func TestDeviceWorkflowKnowledgeChecksFullDigestAndFaults(t *testing.T) {
	request := workflowKnowledgeRequestFixture()
	request.Level = "full"
	ticket := strings.Repeat("c", 64)
	var response map[string]any
	body, err := json.Marshal(request)
	if err != nil || json.Unmarshal(body, &response) != nil {
		t.Fatal("failed to prepare response fixture")
	}
	response["content"] = []byte("different full note")
	response["bytes"] = len("different full note")
	response["layer_sha256"] = domain.Hash([]byte("different full note"))
	wrongFull, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"different full version", http.StatusOK, string(wrongFull), invalidReply},
		{"budget", http.StatusConflict, `{"error":"knowledge_budget_exceeded"}`, domain.KnowledgeBudget},
		{"incorrect budget status", http.StatusBadRequest, `{"error":"knowledge_budget_exceeded"}`, invalidReply},
		{"duplicate error", http.StatusConflict, `{"error":"knowledge_budget_exceeded","error":"knowledge_budget_exceeded"}`, invalidReply},
		{"unexpected error field", http.StatusConflict, `{"error":"knowledge_budget_exceeded","content":"private"}`, invalidReply},
		{"arbitrary error", http.StatusConflict, `{"error":"private material"}`, invalidReply},
		{"arbitrary body", http.StatusInternalServerError, "private material", invalidReply},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			t.Cleanup(server.Close)
			device, err := NewDeviceClient(server.URL, ticket)
			if err != nil {
				t.Fatal(err)
			}
			got, err := device.ReadWorkflowKnowledgeLayer(t.Context(), request)
			if err != tt.want || got != (domain.WorkflowKnowledgeLayer{}) {
				t.Fatalf("knowledge result %+v (%v), want empty and %v", got, err, tt.want)
			}
		})
	}
}
