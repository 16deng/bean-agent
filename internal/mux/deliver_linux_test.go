//go:build linux

package mux

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeliverPatchSafelyWorkingTreeAndConflictBranchFallback(t *testing.T) {
	repo := initTestGitRepo(t)
	// Seed a tracked file so we can test both clean apply and dirty-file conflict fallback.
	if err := os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "shared.txt"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "add shared"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}

	// 1. Worker commits a new file inside its detached worktree; WorktreeDiffFrom captures it.
	wtRoot := t.TempDir()
	wt1, err := CreateTaskWorktree(repo, wtRoot, "clean")
	if err != nil {
		t.Fatal(err)
	}
	defer RemoveTaskWorktree(repo, wt1)
	base1, err := WorktreeHead(wt1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt1, "feature.txt"), []byte("new feature\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", wt1, "add", "feature.txt").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v (%s)", err, string(out))
	}
	if out, err := exec.Command("git", "-C", wt1, "-c", "user.name=W", "-c", "user.email=w@local", "commit", "--no-gpg-sign", "--no-verify", "-qm", "worker commit").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v (%s)", err, string(out))
	}
	stat1, patch1, err := WorktreeDiffFrom(wt1, base1)
	if err != nil || !strings.Contains(stat1, "feature.txt") || !strings.Contains(patch1, "new feature") {
		t.Fatalf("WorktreeDiffFrom missed worker commit: stat=%q patch=%q err=%v", stat1, patch1, err)
	}

	rec1, err := DeliverPatchSafely(repo, "plan-1", "clean", nil, patch1)
	if err != nil || rec1.Mode != DeliveryWorkingTree {
		t.Fatalf("DeliverPatchSafely(clean) = %+v, %v", rec1, err)
	}
	gotFeature, err := os.ReadFile(filepath.Join(repo, "feature.txt"))
	if err != nil || string(gotFeature) != "new feature\n" {
		t.Fatalf("working tree missing feature.txt: %q %v", string(gotFeature), err)
	}

	// 2. Dirty user edit on shared.txt -> MUST preserve user edit and save worker change to a new branch.
	if err := os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("user local edit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	wt2, err := CreateTaskWorktree(repo, wtRoot, "conflict")
	if err != nil {
		t.Fatal(err)
	}
	defer RemoveTaskWorktree(repo, wt2)
	base2, _ := WorktreeHead(wt2)
	if err := os.WriteFile(filepath.Join(wt2, "shared.txt"), []byte("worker change\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, patch2, err := WorktreeDiffFrom(wt2, base2)
	if err != nil {
		t.Fatal(err)
	}

	rec2, err := DeliverPatchSafely(repo, "plan-1", "conflict", nil, patch2)
	if err != nil || rec2.Mode != DeliveryBranch || rec2.Branch != "bean/plan-1/conflict" {
		t.Fatalf("DeliverPatchSafely(conflict) = %+v, %v", rec2, err)
	}
	// Verify user's local uncommitted edit was NOT overwritten.
	gotUser, err := os.ReadFile(filepath.Join(repo, "shared.txt"))
	if err != nil || string(gotUser) != "user local edit\n" {
		t.Fatalf("user edit was overwritten: %q %v", string(gotUser), err)
	}
	// Verify the new branch contains the worker's change.
	branchContent, err := exec.Command("git", "-C", repo, "show", rec2.Branch+":shared.txt").Output()
	if err != nil || string(branchContent) != "worker change\n" {
		t.Fatalf("branch %s shared.txt = %q, %v", rec2.Branch, string(branchContent), err)
	}

	// 3. No-changes and rejection paths.
	recEmpty, err := DeliverPatchSafely(repo, "plan-1", "noop", nil, "")
	if err != nil || recEmpty.Mode != DeliveryNoChanges {
		t.Fatalf("DeliverPatchSafely(empty) = %+v, %v", recEmpty, err)
	}
	if _, err := DeliverPatchSafely(repo, "plan-1", "Bad ID", nil, patch1); err == nil {
		t.Fatal("accepted invalid task ID")
	}
	if _, err := DeliverPatchSafely(t.TempDir(), "plan-1", "api", nil, patch1); err == nil {
		t.Fatal("accepted non-Git directory")
	}
}

func TestMuxTUIDeliveryLandsCodeAndReportsSummaryToMain(t *testing.T) {
	repo := initTestGitRepo(t)
	master, slave, err := openPTY(24, 110)
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()

	sockRecord := filepath.Join(t.TempDir(), "sock.path")
	mainLog := filepath.Join(t.TempDir(), "main.log")
	mainScript := filepath.Join(t.TempDir(), "main.sh")
	// Main script records BEAN_MUX_SOCKET and logs every line it receives on stdin.
	if err := os.WriteFile(mainScript, []byte("#!/bin/sh\nprintf '%s' \"$BEAN_MUX_SOCKET\" > "+sockRecord+"\nwhile IFS= read -r line; do printf '%s\\n' \"$line\" >> "+mainLog+"; done\n"), 0700); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- Command([]string{"--dir", repo, "--main", mainScript}, slave, slave, os.Stderr)
	}()

	go func() {
		var buf [4096]byte
		for {
			if _, err := master.Read(buf[:]); err != nil {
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
		Goal:  "Deliver file",
		Tasks: []DispatchTask{{ID: "api", Title: "Create delivered.txt", Brief: "write file", Worker: "/bin/sh"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Approve plan (Human Confirmation #1) -> launches worker "api".
	time.Sleep(120 * time.Millisecond)
	_, _ = master.Write([]byte{0x07}) // Ctrl+G -> sidebar
	time.Sleep(60 * time.Millisecond)
	_, _ = master.Write([]byte("c"))
	time.Sleep(60 * time.Millisecond)
	_, _ = master.Write([]byte("y"))
	time.Sleep(200 * time.Millisecond)

	// Worker creates delivered.txt in its worktree.
	_, _ = master.Write([]byte("printf 'shipped-ok\\n' > delivered.txt\n"))
	time.Sleep(150 * time.Millisecond)

	// Accept task (Human Confirmation #2) -> applies to working tree & notifies Main session.
	_, _ = master.Write([]byte{0x07}) // Ctrl+G -> sidebar
	time.Sleep(60 * time.Millisecond)
	_, _ = master.Write([]byte("d")) // inspect & accept
	time.Sleep(100 * time.Millisecond)
	_, _ = master.Write([]byte("y")) // accept & deliver
	time.Sleep(250 * time.Millisecond)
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

	// Verify delivered.txt landed in the repo's working tree.
	got, err := os.ReadFile(filepath.Join(repo, "delivered.txt"))
	if err != nil || string(got) != "shipped-ok\n" {
		t.Fatalf("delivered.txt in working tree = %q, %v", string(got), err)
	}
	// Verify Main session received the delivery summary.
	mainReceived, err := os.ReadFile(mainLog)
	if err != nil || !strings.Contains(string(mainReceived), "[BeanAgent Delivery] task=api landed=working_tree") {
		t.Fatalf("main session log = %q, %v", string(mainReceived), err)
	}
}
