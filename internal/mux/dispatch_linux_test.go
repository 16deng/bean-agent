//go:build linux

package mux

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "base"},
	} {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	return repo
}

func TestBridgeDispatchAndRD01BindingAndWorktree(t *testing.T) {
	repo := initTestGitRepo(t)
	// Write a synthetic RD-01 project binding into the repo's git common dir.
	commonOut, err := exec.Command("git", "-C", repo, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		t.Fatal(err)
	}
	head, err := WorktreeHead(repo)
	if err != nil {
		t.Fatal(err)
	}
	binding := domain.ProjectBinding{ProjectID: "demo-proj", Name: "Demo Project", ControlAddr: "127.0.0.1:8389", InitialCommit: head}
	rawBinding, _ := json.Marshal(binding)
	if err := os.WriteFile(filepath.Join(strings.TrimSpace(string(commonOut)), project.BindingFile), rawBinding, 0600); err != nil {
		t.Fatal(err)
	}
	_, gotBinding, err := project.ReadRepositoryBinding(t.Context(), repo)
	if err != nil || gotBinding.ProjectID != "demo-proj" || gotBinding.Name != "Demo Project" {
		t.Fatalf("ReadRepositoryBinding = %+v, %v", gotBinding, err)
	}

	// Start Unix socket bridge and submit a plan via dispatchCommand.
	backend := NewMemoryDispatchBackend()
	updated := make(chan struct{}, 2)
	bridge, err := StartBridgeServer(backend, func() { updated <- struct{}{} })
	if err != nil {
		t.Fatalf("StartBridgeServer: %v", err)
	}
	defer bridge.Close()

	planJSON := `{"goal":"Ship API","tasks":[{"id":"api","title":"Build API","brief":"Do it","worker":"/bin/sh"}]}`
	var out bytes.Buffer
	if err := dispatchCommand([]string{"--socket", bridge.SocketPath()}, strings.NewReader(planJSON), &out); err != nil {
		t.Fatalf("dispatchCommand: %v", err)
	}
	if !strings.Contains(out.String(), `"status":"pending_confirm"`) {
		t.Fatalf("unexpected dispatch receipt: %s", out.String())
	}
	select {
	case <-updated:
	case <-time.After(time.Second):
		t.Fatal("onUpdate not triggered on plan submission")
	}

	// Rejection cases: missing socket, unknown field, invalid JSON.
	if err := dispatchCommand([]string{"--socket", ""}, strings.NewReader(planJSON), &out); err == nil {
		t.Fatal("expected error for empty socket")
	}
	if err := dispatchCommand([]string{"--socket", bridge.SocketPath()}, strings.NewReader(`{"goal":"x","extra":1}`), &out); err == nil {
		t.Fatal("expected error for unknown JSON field")
	}

	// Real Git worktree creation & cleanup.
	wtParent := t.TempDir()
	wtPath, err := CreateTaskWorktree(repo, wtParent, "api")
	if err != nil {
		t.Fatalf("CreateTaskWorktree: %v", err)
	}
	if _, err := os.Stat(wtPath); err != nil {
		t.Fatalf("worktree missing: %v", err)
	}
	RemoveTaskWorktree(repo, wtPath)
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("worktree was not removed: %v", err)
	}

	// Non-Git directory must be rejected.
	if _, err := CreateTaskWorktree(t.TempDir(), wtParent, "api"); err == nil {
		t.Fatal("CreateTaskWorktree accepted non-Git directory")
	}
}

func TestMuxTUIDispatchConfirmLaunchesWorktreeWorker(t *testing.T) {
	repo := initTestGitRepo(t)
	master, slave, err := openPTY(24, 100)
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	defer master.Close()
	defer slave.Close()

	// Create a synthetic main script that records BEAN_MUX_SOCKET so our test can
	// submit a plan through the exact bridge the main CLI receives.
	sockRecord := filepath.Join(t.TempDir(), "sock.path")
	mainScript := filepath.Join(t.TempDir(), "main-cli.sh")
	if err := os.WriteFile(mainScript, []byte("#!/bin/sh\nprintf '%s' \"$BEAN_MUX_SOCKET\" > "+sockRecord+"\nexec /bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- Command([]string{"--foreground", "--dir", repo, "--main", mainScript}, slave, slave, os.Stderr)
	}()

	outputCh := make(chan string, 1)
	go func() {
		var sb strings.Builder
		var buf [4096]byte
		for {
			n, err := master.Read(buf[:])
			if n > 0 {
				sb.Write(buf[:n])
			}
			if err != nil {
				outputCh <- sb.String()
				return
			}
		}
	}()

	// Wait until the main CLI publishes BEAN_MUX_SOCKET.
	var sockPath string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(sockRecord); err == nil && len(raw) > 0 {
			sockPath = string(raw)
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if sockPath == "" {
		t.Fatal("main session did not receive BEAN_MUX_SOCKET")
	}

	// Submit a 2-task plan (api -> tests): before confirmation, zero workers run.
	_, err = SubmitPlanToSocket(sockPath, DispatchPlan{
		Goal: "Implement rate limit",
		Tasks: []DispatchTask{
			{ID: "api", Title: "API limiter", Brief: "Add limiter", Worker: "/bin/sh"},
			{ID: "tests", Title: "Verify", Brief: "Test it", Worker: "/bin/sh", DependsOn: []string{"api"}},
		},
	})
	if err != nil {
		t.Fatalf("SubmitPlanToSocket: %v", err)
	}

	time.Sleep(150 * time.Millisecond)
	_, _ = master.Write([]byte{0x02, 's'}) // prefix (Ctrl+B) + s -> sidebar
	time.Sleep(80 * time.Millisecond)
	_, _ = master.Write([]byte("c")) // open confirm card
	time.Sleep(80 * time.Millisecond)
	_, _ = master.Write([]byte("r")) // toggle review on task 0
	time.Sleep(80 * time.Millisecond)
	_, _ = master.Write([]byte("y")) // approve & launch ready task ("api")
	time.Sleep(200 * time.Millisecond)
	_, _ = master.Write([]byte("echo WORKER_WT_OK=$BEAN_TASK_ID\n"))
	time.Sleep(150 * time.Millisecond)
	_, _ = master.Write([]byte{0x11}) // Ctrl+Q arms quit confirmation
	time.Sleep(80 * time.Millisecond)
	_, _ = master.Write([]byte{0x11}) // second Ctrl+Q confirms quit

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("mux.Command returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bean mux to quit")
	}
	_ = slave.Close()
	_ = master.Close()
	screen := <-outputCh

	for _, want := range []string{"CONFIRM DISPATCH PLAN", "Implement rate limit", "review:on", "WORKER_WT_OK=api"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("expected %q in rendered TUI output", want)
		}
	}
}
