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
		done <- Command([]string{"--foreground", "--dir", repo, "--main", mainScript}, slave, slave, os.Stderr)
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
	_, _ = master.Write([]byte{0x02, 's'}) // prefix (Ctrl+B) + s -> sidebar
	time.Sleep(60 * time.Millisecond)
	_, _ = master.Write([]byte("c"))
	time.Sleep(60 * time.Millisecond)
	_, _ = master.Write([]byte("y"))
	time.Sleep(200 * time.Millisecond)

	// Worker creates delivered.txt in its worktree.
	_, _ = master.Write([]byte("printf 'shipped-ok\\n' > delivered.txt\n"))
	time.Sleep(150 * time.Millisecond)

	// Accept task (Human Confirmation #2) -> applies to working tree & notifies Main session.
	_, _ = master.Write([]byte{0x02, 's'}) // prefix (Ctrl+B) + s -> sidebar
	time.Sleep(60 * time.Millisecond)
	_, _ = master.Write([]byte("d")) // inspect & accept
	time.Sleep(100 * time.Millisecond)
	_, _ = master.Write([]byte("y")) // accept & deliver
	time.Sleep(250 * time.Millisecond)
	_, _ = master.Write([]byte{0x11}) // Ctrl+Q arms quit confirmation
	time.Sleep(80 * time.Millisecond)
	_, _ = master.Write([]byte{0x11}) // second Ctrl+Q confirms quit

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

func TestMuxDeliveryRequiresReopeningAfterWorkerChangesPatch(t *testing.T) {
	repo := initTestGitRepo(t)
	workerTree, err := CreateTaskWorktree(repo, t.TempDir(), "api")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { RemoveTaskWorktree(repo, workerTree) })
	base, err := WorktreeHead(workerTree)
	if err != nil {
		t.Fatal(err)
	}
	backend := NewMemoryDispatchBackend()
	plan, err := backend.SubmitPlan(DispatchPlan{
		Goal: "Deliver file", Tasks: []DispatchTask{{ID: "api", Title: "Create file", Brief: "write file", Worker: "/bin/sh", RequireReview: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.ApprovePlan(plan.ID); err != nil {
		t.Fatal(err)
	}
	if err := backend.MarkTaskRunning("api"); err != nil {
		t.Fatal(err)
	}
	worker, err := StartSession("api", "api", "worker", workerTree, []string{"/bin/sh"}, 24, 80, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(worker.Close)
	worker.Worktree, worker.PlanID, worker.BaseCommit = workerTree, plan.ID, base
	app := &muxApp{dir: repo, rows: 24, cols: 80, backend: backend, sessions: []*Session{worker}}
	path := filepath.Join(workerTree, "deliver.txt")
	if err := os.WriteFile(path, []byte("visible A\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app.openTaskInspectLocked(worker)
	if !strings.Contains(app.inspectPatch, "visible A") {
		t.Fatal("expected the first patch to appear on the inspection page")
	}
	app.handleInspectTaskInputLocked([]byte("v"))
	if !strings.Contains(app.statusMsg, "marked reviewed") {
		t.Fatalf("expected review of the first patch, got %q", app.statusMsg)
	}
	if err := os.WriteFile(path, []byte("unseen B\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app.handleInspectTaskInputLocked([]byte("y"))
	if task, _ := backend.TaskRecord("api"); task.Phase != TaskRunning || len(backend.Deliveries()) != 0 {
		t.Fatalf("stale inspection accepted a replacement patch: phase=%s status=%q", task.Phase, app.statusMsg)
	}
	if _, err := os.Stat(filepath.Join(repo, "deliver.txt")); !os.IsNotExist(err) {
		t.Fatalf("the rejected patch changed the target worktree: %v", err)
	}
	app.openTaskInspectLocked(worker)
	app.handleInspectTaskInputLocked([]byte("y"))
	if task, _ := backend.TaskRecord("api"); task.Phase != TaskRunning || !strings.Contains(app.statusMsg, "requires review") {
		t.Fatalf("the old review authorized the replacement: phase=%s status=%q", task.Phase, app.statusMsg)
	}
	app.handleInspectTaskInputLocked([]byte("v"))
	app.dir = t.TempDir()
	app.handleInspectTaskInputLocked([]byte("y"))
	if task, _ := backend.TaskRecord("api"); task.Phase != TaskRunning || len(backend.Deliveries()) != 0 || !strings.Contains(app.statusMsg, "delivery error") {
		t.Fatalf("failed landing consumed the confirmation: phase=%s status=%q", task.Phase, app.statusMsg)
	}
	app.dir = repo
	app.handleInspectTaskInputLocked([]byte("y"))
	if got, err := os.ReadFile(filepath.Join(repo, "deliver.txt")); err != nil || string(got) != "unseen B\n" {
		t.Fatalf("checking the replacement did not deliver it: %q, %v", got, err)
	}
	if receipts := backend.Deliveries(); len(receipts) != 1 {
		t.Fatalf("want one receipt after inspecting the replacement, got %d", len(receipts))
	}
}

func TestDeliverPatchSafelyProtectsRenameSourceAndNonASCIIDirtyFiles(t *testing.T) {
	repo := initTestGitRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("alpha\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "中文.txt"), []byte("line1\nline2\nline3\nline4\nline5\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "a.txt", "中文.txt"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "seed files"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}

	wtRoot := t.TempDir()

	// Case 1: Worker renames a.txt -> b.txt while user has dirty local edit in a.txt.
	wtRename, err := CreateTaskWorktree(repo, wtRoot, "rename")
	if err != nil {
		t.Fatal(err)
	}
	defer RemoveTaskWorktree(repo, wtRename)
	baseRename, _ := WorktreeHead(wtRename)
	if out, err := exec.Command("git", "-C", wtRename, "mv", "a.txt", "b.txt").CombinedOutput(); err != nil {
		t.Fatalf("git mv: %v (%s)", err, string(out))
	}
	_, renamePatch, err := WorktreeDiffFrom(wtRename, baseRename)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("user dirty alpha\n"), 0600); err != nil {
		t.Fatal(err)
	}
	recRename, err := DeliverPatchSafely(repo, "plan-1", "rename", nil, renamePatch)
	if err != nil || recRename.Mode != DeliveryBranch {
		t.Fatalf("DeliverPatchSafely(rename on dirty source) = %+v, %v (want DeliveryBranch)", recRename, err)
	}
	gotA, err := os.ReadFile(filepath.Join(repo, "a.txt"))
	if err != nil || string(gotA) != "user dirty alpha\n" {
		t.Fatalf("dirty rename source a.txt was modified or deleted: %q %v", string(gotA), err)
	}
	if _, err := os.Stat(filepath.Join(repo, "b.txt")); !os.IsNotExist(err) {
		t.Fatal("b.txt should not have been created in dirty working tree")
	}

	// Case 2: Worker edits non-overlapping line 5 of 中文.txt while user has dirty edit on line 1.
	wtUTF8, err := CreateTaskWorktree(repo, wtRoot, "utf8")
	if err != nil {
		t.Fatal(err)
	}
	defer RemoveTaskWorktree(repo, wtUTF8)
	baseUTF8, _ := WorktreeHead(wtUTF8)
	if err := os.WriteFile(filepath.Join(wtUTF8, "中文.txt"), []byte("line1\nline2\nline3\nline4\nworker-line5\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, utf8Patch, err := WorktreeDiffFrom(wtUTF8, baseUTF8)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "中文.txt"), []byte("user-line1\nline2\nline3\nline4\nline5\n"), 0600); err != nil {
		t.Fatal(err)
	}
	recUTF8, err := DeliverPatchSafely(repo, "plan-1", "utf8", nil, utf8Patch)
	if err != nil || recUTF8.Mode != DeliveryBranch {
		t.Fatalf("DeliverPatchSafely(non-ASCII dirty file) = %+v, %v (want DeliveryBranch)", recUTF8, err)
	}
	gotUTF8, err := os.ReadFile(filepath.Join(repo, "中文.txt"))
	if err != nil || string(gotUTF8) != "user-line1\nline2\nline3\nline4\nline5\n" {
		t.Fatalf("dirty non-ASCII file 中文.txt was modified: %q %v", string(gotUTF8), err)
	}
}

func TestDeliverPatchSafelyChecksDirtyNamesLiterally(t *testing.T) {
	for _, source := range []string{"draft notes ", ":(literal)draft-notes"} {
		t.Run(source, func(t *testing.T) {
			verifyDirtyRenameIsolated(t, source)
		})
	}
}

func verifyDirtyRenameIsolated(t *testing.T, source string) {
	t.Helper()
	initial := initTestGitRepo(t)
	repo := filepath.Join(t.TempDir(), "project with trailing space ")
	if err := os.Rename(initial, repo); err != nil {
		t.Fatal(err)
	}
	const target = "delivered notes"
	runGit := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"--literal-pathspecs", "-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
		return string(out)
	}
	sourcePath := filepath.Join(repo, source)
	if err := os.WriteFile(sourcePath, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "--", source)
	runGit(repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "add notes")
	worker, err := CreateTaskWorktree(repo, t.TempDir(), "notes")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { RemoveTaskWorktree(repo, worker) })
	base, err := WorktreeHead(worker)
	if err != nil {
		t.Fatal(err)
	}
	runGit(worker, "mv", "--", source, target)
	_, patch, err := WorktreeDiffFrom(worker, base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sourcePath, []byte("user notes\n"), 0600); err != nil {
		t.Fatal(err)
	}
	before := runGit(repo, "status", "--porcelain", "-z")
	receipt, err := DeliverPatchSafely(repo, "plan-1", "notes", nil, patch)
	if err != nil || receipt.Mode != DeliveryBranch {
		t.Fatalf("delivery = %+v, %v; want a separate branch", receipt, err)
	}
	if got, err := os.ReadFile(sourcePath); err != nil || string(got) != "user notes\n" {
		t.Fatalf("the target worktree changed the user's notes: %q, %v", got, err)
	}
	if got := runGit(repo, "status", "--porcelain", "-z"); got != before {
		t.Fatalf("the target worktree status changed: %q, want %q", got, before)
	}
	if got := runGit(repo, "show", receipt.Branch+":"+target); got != "original\n" {
		t.Fatalf("branch result = %q, want the worker's renamed file", got)
	}
}
