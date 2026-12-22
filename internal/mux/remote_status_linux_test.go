//go:build linux

package mux

import (
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func remoteStatusFixture(runID, state, session, device string) domain.WorkflowRunStatusView {
	return domain.WorkflowRunStatusView{
		ProjectID: "fixture-project", RunID: runID, Attempt: 1,
		AgentState: state, StateSource: "pty", Summary: "Do you want to proceed?",
		AttachSession: session, Device: device, Rows: 24, Cols: 80,
		UpdatedAt: time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC),
	}
}

func TestRemoteStatusBellOnlyOnBlockedTransition(t *testing.T) {
	app := &muxApp{remoteSeen: map[string]string{}, sshTargets: map[string]string{"dev-a": "alice@host"}}
	runID := "run_" + strings.Repeat("a", 64)
	session := "pty_" + strings.Repeat("b", 24)

	app.applyRemoteStatuses([]domain.WorkflowRunStatusView{remoteStatusFixture(runID, "blocked", session, "dev-a")})
	if !app.remoteBell || len(app.remoteStatuses) != 1 || !strings.Contains(app.statusMsg, "blocked") {
		t.Fatalf("first blocked status should ring: bell=%v statuses=%d msg=%q", app.remoteBell, len(app.remoteStatuses), app.statusMsg)
	}
	app.remoteBell = false
	app.applyRemoteStatuses([]domain.WorkflowRunStatusView{remoteStatusFixture(runID, "working", session, "dev-a")})
	if app.remoteBell {
		t.Fatal("working status should not ring")
	}
	app.applyRemoteStatuses([]domain.WorkflowRunStatusView{remoteStatusFixture(runID, "blocked", session, "dev-a")})
	if !app.remoteBell {
		t.Fatal("transition back to blocked should ring")
	}
	app.remoteBell = false
	app.applyRemoteStatuses([]domain.WorkflowRunStatusView{remoteStatusFixture(runID, "blocked", session, "dev-a")})
	if app.remoteBell {
		t.Fatal("steady blocked status rang twice")
	}
}

func TestRemoteTakeoverQueuesBoundedSSHRequest(t *testing.T) {
	runID := "run_" + strings.Repeat("a", 64)
	session := "pty_" + strings.Repeat("b", 24)
	app := &muxApp{
		sshTargets: map[string]string{"dev-a": "alice@worker-01"},
		remoteStatuses: []domain.WorkflowRunStatusView{
			remoteStatusFixture(runID, "working", "pty_other", "dev-a"),
			remoteStatusFixture(runID, "blocked", session, "dev-a"),
		},
	}
	app.requestRemoteTakeoverLocked()
	req := app.takePendingSSH()
	if req == nil || req.Host != "alice@worker-01" || req.Session != session || !req.Validate() {
		t.Fatalf("queued SSH request = %+v", req)
	}
	if again := app.takePendingSSH(); again != nil {
		t.Fatalf("SSH request was not consumed once: %+v", again)
	}

	noTarget := &muxApp{remoteStatuses: app.remoteStatuses}
	noTarget.requestRemoteTakeoverLocked()
	if req := noTarget.takePendingSSH(); req != nil || !strings.Contains(noTarget.statusMsg, "ssh_targets") {
		t.Fatalf("missing ssh target queued %+v msg=%q", req, noTarget.statusMsg)
	}

	noBlocked := &muxApp{sshTargets: map[string]string{"dev-a": "alice@worker-01"}}
	noBlocked.remoteStatuses = []domain.WorkflowRunStatusView{remoteStatusFixture(runID, "working", session, "dev-a")}
	noBlocked.requestRemoteTakeoverLocked()
	if req := noBlocked.takePendingSSH(); req != nil {
		t.Fatalf("working worker queued takeover: %+v", req)
	}
}
