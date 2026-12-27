//go:build linux

package workerengine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestRunWorkflowPTYReportsBlockedAndCapturesPatch(t *testing.T) {
	attachDir, err := os.MkdirTemp("", "bw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(attachDir) })
	t.Setenv("BEAN_WORKER_ATTACH_DIR", attachDir)
	repo := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-qm", "init")
	base := runGit("rev-parse", "HEAD")

	const project = "fixture-project"
	runID := "run_" + strings.Repeat("9", 64)
	digest := strings.Repeat("8", 64)
	issueID := "issue_" + strings.Repeat("7", 64)
	request := domain.WorkflowStartRequest{
		RunID: runID, Attempt: 1, Revision: 2, Digest: digest, Harness: "codex", BaseCommit: base,
	}
	manifest := domain.WorkflowExecuteManifest{
		WorkflowStartReceipt: domain.WorkflowStartReceipt{
			ProjectID: project, PlanRevision: 2, PlanDigest: digest, IssueID: issueID,
			RunID: runID, Attempt: 1, Harness: "codex", BaseCommit: base, Status: "running",
		},
		IssueKey: "issue", Title: "PTY edit", Role: "developer",
		WritePaths: []string{"a.txt"}, ChecksResolved: domain.WorkflowChecks{},
		UpstreamDeliveries: []domain.WorkflowUpstreamDelivery{},
	}

	var mu sync.Mutex
	var blocked domain.WorkflowAgentStatus
	var blockedAt time.Duration
	heartbeats := 0
	start := time.Now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantPath := "/v2/projects/" + project + "/runs/" + runID + "/attempts/1/heartbeat"
		if r.Method != http.MethodPut || r.URL.Path != wantPath {
			http.Error(w, "unexpected path", http.StatusBadRequest)
			return
		}
		var req domain.WorkflowStartRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		status := req.AgentStatus()
		mu.Lock()
		heartbeats++
		if status != nil && status.AgentState == "blocked" && blocked.AgentState == "" {
			blocked = *status
			blockedAt = time.Since(start)
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(domain.WorkflowHeartbeatReceipt{
			WorkflowStartReceipt: domain.WorkflowStartReceipt{
				ProjectID: project, PlanRevision: 2, PlanDigest: digest, IssueID: issueID,
				RunID: runID, Attempt: 1, Harness: "codex", BaseCommit: base, Status: "running",
			},
			LastHeartbeatAt: time.Now().UTC(),
		})
	}))
	defer server.Close()
	device, err := client.NewDeviceClient(server.URL, domain.Hash([]byte("worker-ticket")))
	if err != nil {
		t.Fatal(err)
	}

	script := `test -n "$BEAN_TASK_BRIEF" || exit 3; printf 'Do you want to proceed?\n'; sleep 0.4; printf 'two\n' > a.txt`
	evidence, err := runWorkflowPTY(context.Background(), device, project, request, repo, t.TempDir(), manifest, nil,
		[]string{"/bin/sh", "-c", script}, "BEAN_TASK_BRIEF=fixture")
	if err != nil {
		t.Fatalf("runWorkflowPTY: %v", err)
	}
	if !strings.Contains(evidence.PatchText, "-one") || !strings.Contains(evidence.PatchText, "+two") {
		t.Fatalf("unexpected PTY patch:/n%s", evidence.PatchText)
	}
	if evidence.Summary != "PTY edit" || evidence.Checks == nil {
		t.Fatalf("unexpected evidence: %+v", evidence)
	}
	mu.Lock()
	gotBlocked, elapsed, beats := blocked, blockedAt, heartbeats
	mu.Unlock()
	if gotBlocked.AgentState != "blocked" || gotBlocked.StateSource != "pty" {
		t.Fatalf("blocked status not reported: %+v (heartbeats=%d)", gotBlocked, beats)
	}
	if elapsed >= 2*time.Second || beats == 0 {
		t.Fatalf("blocked report elapsed=%v heartbeats=%d, want <2s", elapsed, beats)
	}
	if gotBlocked.AttachSession != domain.WorkflowAttachSession(runID, 1) || gotBlocked.Rows != 24 || gotBlocked.Cols != 80 {
		t.Fatalf("status metadata = %+v", gotBlocked)
	}
	if strings.Contains(gotBlocked.Summary, "\n") || len(gotBlocked.Summary) > 160 {
		t.Fatalf("unsafe summary: %q", gotBlocked.Summary)
	}
	// Business repo stays unchanged.
	if data, err := os.ReadFile(filepath.Join(repo, "a.txt")); err != nil || string(data) != "one\n" {
		t.Fatalf("business repo modified: %q err=%v", data, err)
	}
}
