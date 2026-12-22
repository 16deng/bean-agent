package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestListWorkflowRunStatusesClient(t *testing.T) {
	const project = "fixture-project"
	runID := "run_" + strings.Repeat("e", 64)
	view := domain.WorkflowRunStatusView{
		ProjectID: project, RunID: runID, Attempt: 1, AgentState: "blocked", StateSource: "pty",
		Summary: "Do you want to proceed?", AttachSession: domain.WorkflowAttachSession(runID, 1), Device: "worker-device",
		Rows: 24, Cols: 80, UpdatedAt: time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC),
	}
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v2/projects/"+project+"/sessions" || r.Header.Get("Authorization") != "Bearer owner-token" {
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode([]domain.WorkflowRunStatusView{view})
	}))
	defer server.Close()
	_ = body
	c := Client{Addr: strings.TrimPrefix(server.URL, "http://"), Token: "owner-token"}
	got, err := c.ListWorkflowRunStatuses(t.Context(), project)
	if err != nil || len(got) != 1 || got[0].RunID != view.RunID || got[0].Summary != view.Summary || !got[0].UpdatedAt.Equal(view.UpdatedAt) {
		t.Fatalf("ListWorkflowRunStatuses = %+v err=%v", got, err)
	}

	// Empty list and malformed/extra field rejection.
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})
	if got, err := c.ListWorkflowRunStatuses(t.Context(), project); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty list = %v err=%v", got, err)
	}
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"project_id":"fixture-project","run_id":"run_` + strings.Repeat("e", 64) + `","attempt":1,"agent_state":"blocked","state_source":"pty","summary":"x","attach_session":"","device":"","rows":0,"cols":0,"updated_at":"2026-12-22T01:00:00Z","extra":1}]`))
	})
	if _, err := c.ListWorkflowRunStatuses(t.Context(), project); err == nil {
		t.Fatal("extra field in status list accepted")
	}
}

func TestHeartbeatWorkflowExecuteCarriesAgentStatus(t *testing.T) {
	const project = "fixture-project"
	ticket := domain.Hash([]byte("device-ticket"))
	runID := "run_" + strings.Repeat("f", 64)
	issueID := "issue_" + strings.Repeat("1", 64)
	baseCommit := strings.Repeat("a", 40)
	digest := strings.Repeat("b", 64)
	var seen domain.WorkflowStartRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.Header.Get("Authorization") != "Device "+ticket {
			http.Error(w, "denied", http.StatusUnauthorized)
			return
		}
		var req domain.WorkflowStartRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		seen = req
		_ = json.NewEncoder(w).Encode(domain.WorkflowHeartbeatReceipt{
			WorkflowStartReceipt: domain.WorkflowStartReceipt{
				ProjectID: project, PlanRevision: 2, PlanDigest: digest, IssueID: issueID,
				RunID: runID, Attempt: 1, Harness: "codex", BaseCommit: baseCommit, Status: "running",
			},
			LastHeartbeatAt: time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC),
		})
	}))
	defer server.Close()
	device, err := NewDeviceClient(server.URL, ticket)
	if err != nil {
		t.Fatal(err)
	}
	request := domain.WorkflowStartRequest{RunID: runID, Attempt: 1, Revision: 2, Digest: digest, Harness: "codex", BaseCommit: baseCommit}
	status := domain.WorkflowAgentStatus{
		AgentState: "blocked", StateSource: "pty", Summary: "Do you want to proceed?",
		AttachSession: domain.WorkflowAttachSession(runID, 1), Rows: 24, Cols: 80,
	}
	receipt, err := device.HeartbeatWorkflowExecute(t.Context(), project, request.WithAgentStatus(status))
	if err != nil || receipt.RunID != runID || receipt.LastHeartbeatAt.IsZero() {
		t.Fatalf("heartbeat with status: %+v err=%v", receipt, err)
	}
	got := seen.AgentStatus()
	if got == nil || *got != status {
		t.Fatalf("server received agent status %+v, want %+v", got, status)
	}
	// Invalid status metadata is rejected locally before any request is sent.
	seen = domain.WorkflowStartRequest{}
	bad := status
	bad.AgentState = "guessing"
	if _, err := device.HeartbeatWorkflowExecute(t.Context(), project, request.WithAgentStatus(bad)); err == nil || seen.RunID != "" {
		t.Fatalf("invalid agent status was sent: err=%v seen=%+v", err, seen)
	}
}
