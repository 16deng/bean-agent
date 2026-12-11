//go:build linux

package mux

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCollabCommentBridgeAndWorktreePatchPropagation(t *testing.T) {
	repo := initTestGitRepo(t)
	backend := NewMemoryDispatchBackend()
	sub, err := backend.SubmitPlan(DispatchPlan{
		Goal: "Propagate diff",
		Tasks: []DispatchTask{
			{ID: "api", Title: "API", Brief: "Create api.txt", Worker: "/bin/sh"},
			{ID: "tests", Title: "Tests", Brief: "Check api.txt", Worker: "/bin/sh", DependsOn: []string{"api"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.ApprovePlan(sub.ID); err != nil {
		t.Fatal(err)
	}
	_ = backend.MarkTaskRunning("api")

	var deliveredText string
	bridge, err := StartBridgeServerWithCallbacks(backend, nil, func(taskID, text string) bool {
		if taskID == "api" {
			deliveredText = text
			return true
		}
		return false
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()

	var out bytes.Buffer
	if err := commentCommand([]string{"--socket", bridge.SocketPath(), "api", "add", "retry", "header"}, &out); err != nil {
		t.Fatalf("commentCommand: %v", err)
	}
	if deliveredText != "add retry header" || !strings.Contains(out.String(), `"delivered":true`) {
		t.Fatalf("unexpected comment delivery: text=%q out=%s", deliveredText, out.String())
	}
	if err := commentCommand([]string{"--socket", bridge.SocketPath(), "onlyone"}, &out); err == nil {
		t.Fatal("accepted commentCommand with missing text")
	}

	// Capture diff from task A worktree and apply it into task B worktree.
	wtParent := t.TempDir()
	wtA, err := CreateTaskWorktree(repo, wtParent, "api")
	if err != nil {
		t.Fatal(err)
	}
	defer RemoveTaskWorktree(repo, wtA)
	if err := os.WriteFile(filepath.Join(wtA, "api.txt"), []byte("hello api\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stat, patch, err := WorktreeDiff(wtA)
	if err != nil || !strings.Contains(stat, "api.txt") || !strings.Contains(patch, "hello api") {
		t.Fatalf("WorktreeDiff: stat=%q patch=%q err=%v", stat, patch, err)
	}

	wtB, err := CreateTaskWorktree(repo, wtParent, "tests")
	if err != nil {
		t.Fatal(err)
	}
	defer RemoveTaskWorktree(repo, wtB)
	if err := ApplyPatchToWorktree(wtB, patch); err != nil {
		t.Fatalf("ApplyPatchToWorktree: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(wtB, "api.txt"))
	if err != nil || string(got) != "hello api\n" {
		t.Fatalf("downstream worktree did not receive upstream file: %q %v", string(got), err)
	}
}

func TestMuxTUICommentAndAcceptAdvancesDownstreamTask(t *testing.T) {
	repo := initTestGitRepo(t)
	master, slave, err := openPTY(24, 110)
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()

	sockRecord := filepath.Join(t.TempDir(), "sock.path")
	mainScript := filepath.Join(t.TempDir(), "main.sh")
	if err := os.WriteFile(mainScript, []byte("#!/bin/sh\nprintf '%s' \"$BEAN_MUX_SOCKET\" > "+sockRecord+"\nexec /bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- Command([]string{"--dir", repo, "--main", mainScript}, slave, slave, os.Stderr)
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

	_, err = SubmitPlanToSocket(sockPath, DispatchPlan{
		Goal: "Chain api to tests",
		Tasks: []DispatchTask{
			{ID: "api", Title: "Create api file", Brief: "write api.txt", Worker: "/bin/sh"},
			{ID: "tests", Title: "Verify api file", Brief: "check api.txt", Worker: "/bin/sh", DependsOn: []string{"api"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Approve plan (Human Confirmation #1) -> launches "api" only; "tests" stays waiting.
	time.Sleep(120 * time.Millisecond)
	_, _ = master.Write([]byte{0x07}) // Ctrl+G -> sidebar
	time.Sleep(60 * time.Millisecond)
	_, _ = master.Write([]byte("c")) // confirm card
	time.Sleep(60 * time.Millisecond)
	_, _ = master.Write([]byte("y")) // approve
	time.Sleep(200 * time.Millisecond)

	// Worker "api" creates api.txt in its isolated worktree.
	_, _ = master.Write([]byte("printf 'from-api\\n' > api.txt\n"))
	time.Sleep(150 * time.Millisecond)

	// Leave a steering Comment on "api" via sidebar -> i -> text -> Enter.
	_, _ = master.Write([]byte{0x07}) // Ctrl+G -> sidebar
	time.Sleep(60 * time.Millisecond)
	_, _ = master.Write([]byte("i")) // open comment composer
	time.Sleep(60 * time.Millisecond)
	_, _ = master.Write([]byte("polish api\r"))
	time.Sleep(150 * time.Millisecond)

	// Open Inspect & Accept via sidebar -> d -> y (Human Confirmation #2, review-free default).
	_, _ = master.Write([]byte{0x07}) // Ctrl+G -> sidebar
	time.Sleep(60 * time.Millisecond)
	_, _ = master.Write([]byte("d")) // inspect & accept view
	time.Sleep(100 * time.Millisecond)
	_, _ = master.Write([]byte("y")) // accept api -> auto-launches "tests" with api.txt!
	time.Sleep(250 * time.Millisecond)

	// Focus is now on newly launched downstream worker "tests"; verify api.txt exists there!
	_, _ = master.Write([]byte("echo NEXT_HAS=$(cat api.txt)\n"))
	time.Sleep(180 * time.Millisecond)
	_, _ = master.Write([]byte{0x11}) // Ctrl+Q -> quit

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("mux.Command error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bean mux to quit")
	}
	_ = slave.Close()
	_ = master.Close()
	screen := <-outputCh

	for _, want := range []string{"COMMENT ON TASK", "INSPECT & ACCEPT", "api.txt", "NEXT_HAS=from-api"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("expected %q in rendered TUI output", want)
		}
	}
}
