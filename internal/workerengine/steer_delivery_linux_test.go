//go:build linux

package workerengine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/mux"
)

type steerReportServer struct {
	t         *testing.T
	mu        sync.Mutex
	states    []domain.SteerStateRequest
	delivered map[int64]*time.Time
}

func (s *steerReportServer) handler(projectID, runID string, steer domain.RunSteer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := "/v2/projects/" + projectID + "/runs/" + runID + "/attempts/" + strconv.Itoa(steer.Attempt) + "/steers/" + strconv.FormatInt(steer.ID, 10) + "/state"
		if r.Method != http.MethodPut || r.URL.Path != want {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		var payload struct {
			Revision       int    `json:"revision"`
			Digest         string `json:"digest"`
			Harness        string `json:"harness"`
			BaseCommit     string `json:"base_commit"`
			Status         string `json:"status"`
			FallbackReason string `json:"fallback_reason"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Revision != 1 || payload.Harness != "codex" {
			http.Error(w, "bad report", http.StatusBadRequest)
			return
		}
		state := domain.SteerStateRequest{Status: payload.Status, FallbackReason: payload.FallbackReason}
		if state.Validate() != nil {
			http.Error(w, "invalid state", http.StatusBadRequest)
			return
		}
		now := time.Now().UTC()
		s.mu.Lock()
		s.states = append(s.states, state)
		updated := steer
		updated.Status = state.Status
		updated.FallbackReason = state.FallbackReason
		updated.CreatedAt, updated.UpdatedAt = now, now
		updated.DeliveredAt = nil
		if state.Status == domain.SteerStatusWrittenToPTY {
			updated.DeliveredAt = &now
			s.delivered[steer.ID] = &now
		}
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(updated)
	})
}

func startSteerSession(t *testing.T, script, out string) *mux.HeadlessSession {
	t.Helper()
	session, err := mux.StartHeadlessSession(mux.HeadlessSpec{
		ID: "steer-test", Name: "steer-test", Dir: t.TempDir(),
		Argv: []string{"/bin/sh", "-c", script}, Env: []string{"STEER_OUT=" + out}, Rows: 24, Cols: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func waitFile(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			return string(data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
	return ""
}

func TestRunSteerDeliveryInjectsOnceAndReportsWritten(t *testing.T) {
	const project = "proj_steer_worker"
	runID := "run_" + strings.Repeat("a", 64)
	steer := domain.RunSteer{
		ID: 42, ProjectID: project, RunID: runID, Attempt: 1, IssueID: "issue_1",
		Actor: "owner", Text: "please check the logs", Status: domain.SteerStatusQueued,
	}
	stateDir := t.TempDir()
	out := filepath.Join(t.TempDir(), "seen.txt")
	session := startSteerSession(t, `IFS= read -r line; printf '%s' "$line" > "$STEER_OUT"`, out)
	reports := &steerReportServer{t: t, delivered: make(map[int64]*time.Time)}
	server := httptest.NewServer(reports.handler(project, runID, steer))
	defer server.Close()
	device, err := client.NewDeviceClient(server.URL, domain.Hash([]byte("worker-ticket")))
	if err != nil {
		t.Fatal(err)
	}
	wal, err := openSteerWAL(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	request := domain.WorkflowStartRequest{RunID: runID, Attempt: 1, Revision: 1, Digest: strings.Repeat("b", 64), Harness: "codex", BaseCommit: strings.Repeat("c", 40)}
	deliverRunSteer(t.Context(), device, project, request, session, wal, steer)

	if got := waitFile(t, out); got != steer.Text {
		t.Fatalf("injected line = %q, want %q", got, steer.Text)
	}
	reports.mu.Lock()
	states := append([]domain.SteerStateRequest(nil), reports.states...)
	reports.mu.Unlock()
	if len(states) != 1 || states[0] != (domain.SteerStateRequest{Status: domain.SteerStatusWrittenToPTY}) {
		t.Fatalf("reports = %+v", states)
	}
	rec, exists, err := wal.load(steer.RunID, steer.Attempt, steer.ID)
	if err != nil || !exists || rec.Status != domain.SteerStatusWrittenToPTY {
		t.Fatalf("WAL after write = %+v exists=%v err=%v", rec, exists, err)
	}
}

func TestRunSteerCrashRecoveryReportsUnknownWithoutReinjecting(t *testing.T) {
	const project = "proj_steer_worker"
	runID := "run_" + strings.Repeat("d", 64)
	steer := domain.RunSteer{
		ID: 43, ProjectID: project, RunID: runID, Attempt: 1, IssueID: "issue_1",
		Actor: "main", Text: "must never be injected twice", Status: domain.SteerStatusQueued,
	}
	stateDir := t.TempDir()
	out := filepath.Join(t.TempDir(), "seen.txt")
	session := startSteerSession(t, `IFS= read -r line; printf '%s' "$line" > "$STEER_OUT"`, out)
	wal, err := openSteerWAL(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a previous worker that persisted the intent and crashed before
	// recording any outcome or acknowledging the server.
	if _, shouldWrite, err := wal.prepare(steer, time.Now().UTC()); err != nil || !shouldWrite {
		t.Fatalf("pre-crash prepare = %v/%v", shouldWrite, err)
	}
	restarted, err := openSteerWAL(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	reports := &steerReportServer{t: t, delivered: make(map[int64]*time.Time)}
	server := httptest.NewServer(reports.handler(project, runID, steer))
	defer server.Close()
	device, err := client.NewDeviceClient(server.URL, domain.Hash([]byte("worker-ticket")))
	if err != nil {
		t.Fatal(err)
	}
	request := domain.WorkflowStartRequest{RunID: runID, Attempt: 1, Revision: 1, Digest: strings.Repeat("e", 64), Harness: "codex", BaseCommit: strings.Repeat("f", 40)}
	deliverRunSteer(t.Context(), device, project, request, session, restarted, steer)

	time.Sleep(350 * time.Millisecond)
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("crash recovery re-injected bytes (err=%v)", err)
	}
	reports.mu.Lock()
	states := append([]domain.SteerStateRequest(nil), reports.states...)
	reports.mu.Unlock()
	if len(states) != 1 || states[0] != (domain.SteerStateRequest{Status: domain.SteerStatusDeliveryUnknown}) {
		t.Fatalf("crash recovery reports = %+v", states)
	}
	rec, exists, err := restarted.load(steer.RunID, steer.Attempt, steer.ID)
	if err != nil || !exists || rec.Status != domain.SteerStatusDeliveryUnknown {
		t.Fatalf("WAL after crash recovery = %+v exists=%v err=%v", rec, exists, err)
	}
}
