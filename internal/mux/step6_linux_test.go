//go:build linux

package mux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/brain"
	"github.com/16deng/bean-agent/internal/workspace"
)

func gitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initStep6Repo(t *testing.T) (repo, base string) {
	t.Helper()
	repo = t.TempDir()
	gitTest(t, repo, "init", "-q")
	gitTest(t, repo, "config", "user.name", "Test")
	gitTest(t, repo, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".env\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, repo, "add", ".")
	gitTest(t, repo, "commit", "-qm", "init")
	return repo, gitTest(t, repo, "rev-parse", "HEAD")
}

func addFakeWorkerSession(t *testing.T, app *muxApp, id, name string) *Session {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	sess := &Session{ID: id, Name: name, Role: "worker", VT: NewVT(10, 40), master: writer}
	app.sessions = append(app.sessions, sess)
	t.Cleanup(func() {
		_ = writer.Close()
		_ = reader.Close()
	})
	return sess
}

func TestDirConflictPromptWorktreeAndQueue(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo, _ := initStep6Repo(t)
	app, _ := newStateTestApp(t, 1, false, 0x02)
	app.dir = repo
	app.project = "proj"
	app.discovered = []DiscoveredCLI{{ID: "sh", Label: "sh", Path: "/bin/sh"}}
	app.focus = focusNewSession
	app.pickerIdx = 0
	defer app.closeAll()

	// Enter picker while the main session is active -> conflict prompt instead
	// of starting a second same-directory writer.
	app.handleInput([]byte("\r"))
	if app.dirPrompt == nil || len(app.sessions) != 1 {
		t.Fatalf("expected dir conflict prompt: prompt=%v sessions=%d", app.dirPrompt, len(app.sessions))
	}
	frame := app.renderFrame()
	for _, want := range []string{"当前目录已有活跃会话", "[W] 新建 Worktree", "[Enter] 同目录排队", "[Esc] 取消"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("dir conflict prompt frame missing %q", want)
		}
	}

	// W creates a managed worktree under ~/.bean/worktrees/<project>/ and starts there.
	app.handleInput([]byte("W"))
	if app.dirPrompt != nil || len(app.sessions) != 2 {
		t.Fatalf("W should start worktree session: prompt=%v sessions=%d", app.dirPrompt, len(app.sessions))
	}
	wtSess := app.sessions[1]
	if wtSess.Worktree == "" || !strings.HasPrefix(wtSess.Worktree, filepath.Join(home, ".bean", "worktrees", "proj")) {
		t.Fatalf("worktree session path = %q", wtSess.Worktree)
	}
	if data, err := os.ReadFile(filepath.Join(wtSess.Worktree, "a.txt")); err != nil || string(data) != "one\n" {
		t.Fatalf("worktree missing checkout: %q err=%v", data, err)
	}

	// Enter on the conflict prompt queues in waiting_local_directory until the
	// front directory lock is released.
	repo2, _ := initStep6Repo(t)
	held, ok, err := workspace.TryLockDir(repo2)
	if err != nil || !ok {
		t.Fatalf("TryLockDir: ok=%v err=%v", ok, err)
	}
	app2, _ := newStateTestApp(t, 1, false, 0x02)
	app2.dir = repo2
	app2.project = "proj2"
	app2.discovered = app.discovered
	app2.focus = focusNewSession
	app2.pickerIdx = 0
	defer app2.closeAll()
	app2.handleInput([]byte("\r"))
	if app2.dirPrompt == nil {
		t.Fatal("expected dir conflict prompt for second app")
	}
	app2.handleInput([]byte("\r"))
	if app2.dirPrompt != nil || len(app2.sessions) != 1 {
		t.Fatalf("queued start should not start immediately: prompt=%v sessions=%d", app2.dirPrompt, len(app2.sessions))
	}
	if !strings.Contains(app2.statusMsg, "waiting_local_directory") {
		t.Fatalf("statusMsg=%q, want waiting_local_directory", app2.statusMsg)
	}
	held.Release()
	deadline := time.Now().Add(3 * time.Second)
	for len(app2.sessions) < 2 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	app2.mu.Lock()
	n := len(app2.sessions)
	status := app2.statusMsg
	app2.mu.Unlock()
	if n != 2 || !strings.Contains(status, "started") {
		t.Fatalf("queued session did not start after lock release: sessions=%d status=%q", n, status)
	}
}

func TestWorktreeCloseGuardKeepForceDeleteAndCleanAuto(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo, base := initStep6Repo(t)
	root := filepath.Join(t.TempDir(), "wtroot")
	app, _ := newStateTestApp(t, 1, false, 0x02)
	app.dir = repo
	app.focus = focusSidebar
	defer app.closeAll()

	// 1. Dirty worktree: requires confirmation; K keeps the worktree.
	wt1, err := workspace.CreateWorktree(context.Background(), repo, root, "w-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt1, "dirty.txt"), []byte("unsaved\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s1 := addFakeWorkerSession(t, app, "w-1", "worker-1")
	s1.Worktree = wt1
	s1.BaseCommit = base
	app.selected = len(app.sessions) - 1
	app.handleInput([]byte("x"))
	if app.wtClosePrompt == nil {
		t.Fatal("dirty worktree close must require confirmation")
	}
	frame := app.renderFrame()
	for _, want := range []string{"[K] 保留", "[D] 强制删除", "[Esc] 取消", "未提交改动"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("worktree close prompt missing %q", want)
		}
	}
	app.handleInput([]byte("K"))
	app.closeWG.Wait()
	if app.wtClosePrompt != nil || len(app.sessions) != 1 {
		t.Fatalf("K should close session while keeping worktree: prompt=%v sessions=%d", app.wtClosePrompt, len(app.sessions))
	}
	if _, err := os.Stat(filepath.Join(wt1, "dirty.txt")); err != nil {
		t.Fatalf("K removed dirty worktree: %v", err)
	}

	// 2. Uncommitted changes + committed work: D force-deletes.
	wt2, err := workspace.CreateWorktree(context.Background(), repo, root, "w-2")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt2, "work.txt"), []byte("v1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, wt2, "add", "work.txt")
	gitTest(t, wt2, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "work")
	if err := os.WriteFile(filepath.Join(wt2, "dirty2.txt"), []byte("dirty\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s2 := addFakeWorkerSession(t, app, "w-2", "worker-2")
	s2.Worktree = wt2
	s2.BaseCommit = base
	app.selected = len(app.sessions) - 1
	app.handleInput([]byte("x"))
	if app.wtClosePrompt == nil || !strings.Contains(app.wtClosePrompt.Reason, "未合并提交") {
		t.Fatalf("expected dirty+unmerged prompt, got %+v", app.wtClosePrompt)
	}
	app.handleInput([]byte("D"))
	app.closeWG.Wait()
	if len(app.sessions) != 1 {
		t.Fatalf("D should close session, sessions=%d", len(app.sessions))
	}
	if _, err := os.Stat(wt2); !os.IsNotExist(err) {
		t.Fatalf("D should force-delete worktree, stat err=%v", err)
	}

	// 3. Clean worktree auto-removes without confirmation.
	wt3, err := workspace.CreateWorktree(context.Background(), repo, root, "w-3")
	if err != nil {
		t.Fatal(err)
	}
	s3 := addFakeWorkerSession(t, app, "w-3", "worker-3")
	s3.Worktree = wt3
	s3.BaseCommit = base
	app.selected = len(app.sessions) - 1
	app.handleInput([]byte("x"))
	if app.wtClosePrompt != nil {
		t.Fatalf("clean worktree should close without prompt: %+v", app.wtClosePrompt)
	}
	app.closeWG.Wait()
	if len(app.sessions) != 1 {
		t.Fatalf("clean close failed, sessions=%d", len(app.sessions))
	}
	if _, err := os.Stat(wt3); !os.IsNotExist(err) {
		t.Fatalf("clean worktree should auto-remove, stat err=%v", err)
	}
}

func TestReviewerDiffCardsPromptAndDrawerOutput(t *testing.T) {
	repo, _ := initStep6Repo(t)
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app, _ := newStateTestApp(t, 1, false, 0x02)
	app.dir = repo
	store := brain.NewStore(filepath.Join(t.TempDir(), "brain-proj"))
	if err := store.SaveCard(brain.Card{
		ID: "review-card", Title: "Reviewer memory card", Kind: brain.KindConstraint,
		Revision: 1, UpdatedAt: time.Now().UTC(), Body: "Check diff carefully.",
	}); err != nil {
		t.Fatal(err)
	}
	app.brainStore = store
	prompts := make(chan string, 1)
	app.reviewerRunner = func(_ context.Context, prompt string) (string, error) {
		prompts <- prompt
		return "REVIEW_OK: no blocking issues\nnote: add a test", nil
	}
	app.handleInput([]byte{0x02, 'r'})
	if app.drawer != drawerReview {
		t.Fatalf("prefix r should open drawerReview, got %v", app.drawer)
	}
	var prompt string
	select {
	case prompt = <-prompts:
	case <-time.After(2 * time.Second):
		t.Fatal("reviewer runner was not invoked")
	}
	for _, want := range []string{"Reviewer memory card", "Check diff carefully.", "diff --git", "a.txt", "one", "two"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("reviewer prompt missing %q:\n%s", want, prompt)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	frame := ""
	for time.Now().Before(deadline) {
		frame = app.renderFrame()
		if strings.Contains(frame, "REVIEW_OK: no blocking issues") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(frame, "REVIEW_OK: no blocking issues") || !strings.Contains(frame, "Review") {
		t.Fatalf("review drawer missing output:\n%s", frame)
	}
	app.handleInput([]byte{0x1b})
	if app.drawer != drawerNone {
		t.Fatalf("Esc should close review drawer, got %v", app.drawer)
	}
}

func TestSGRMouseScrollClickSidebarAndBottomZones(t *testing.T) {
	app, _ := newStateTestApp(t, 2, false, 0x02)
	// Fill session 1 with enough lines to create scrollback.
	var b strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&b, "row%02d\r\n", i)
	}
	if _, err := app.sessions[0].VT.Write([]byte(b.String())); err != nil {
		t.Fatal(err)
	}
	if app.sessions[0].VT.ScrollbackLen() == 0 {
		t.Fatal("setup produced no scrollback")
	}
	// Wheel up scrolls back; wheel down scrolls forward; input never reaches PTY.
	app.handleInput(sgrMouseSequence(mouseWheelUp, 5, 5, false))
	if app.sessions[0].VT.ScrollOffset() == 0 {
		t.Fatal("wheel up did not scroll into history")
	}
	before := app.sessions[0].VT.ScrollOffset()
	app.handleInput(sgrMouseSequence(mouseWheelDown, 5, 5, false))
	if app.sessions[0].VT.ScrollOffset() >= before {
		t.Fatalf("wheel down did not scroll forward: %d -> %d", before, app.sessions[0].VT.ScrollOffset())
	}
	if app.sessions[0].VT.ScrollOffset() > 0 {
		app.sessions[0].VT.ScrollToBottom()
	}

	// Sidebar click on session 2 row selects it.
	app.focus = focusTerminal
	app.mode = modeTerminal
	app.selected = 0
	// paneRow=2; row 4 is local row 2 -> SESSIONS header(0)+session0(1)+session1(2).
	app.handleInput(sgrMouseSequence(mouseButtonLeft, 5, 4, false))
	if app.selected != 1 {
		t.Fatalf("sidebar click should select session 2, selected=%d", app.selected)
	}
	// Release events and typing still behave.
	app.handleInput(sgrMouseSequence(mouseButtonLeft, 5, 2, true))
	if app.selected != 1 {
		t.Fatalf("mouse release altered selection: %d", app.selected)
	}

	// Bottom row three zones: left toggles sidebar, center memory, right inbox.
	app.handleInput(sgrMouseSequence(mouseButtonLeft, 10, 24, false))
	if app.focus != focusSidebar || app.mode != modeNavigate {
		t.Fatalf("bottom-left click should toggle sidebar: focus=%v mode=%v", app.focus, app.mode)
	}
	app.handleInput(sgrMouseSequence(mouseButtonLeft, 50, 24, false))
	if app.drawer != drawerBrain {
		t.Fatalf("bottom-center click should open brain drawer, got %v", app.drawer)
	}
	if frame := app.renderFrame(); !strings.Contains(frame, "Project Brain") {
		t.Fatalf("brain drawer not rendered after click:\n%s", frame)
	}
	app.handleInput(sgrMouseSequence(mouseButtonLeft, 90, 24, false))
	if app.drawer != drawerInbox {
		t.Fatalf("bottom-right click should open inbox drawer, got %v", app.drawer)
	}
	if frame := app.renderFrame(); !strings.Contains(frame, "Inbox") {
		t.Fatalf("inbox drawer not rendered after click:\n%s", frame)
	}
}

func TestParseSGRMouseRejectsMalformed(t *testing.T) {
	for _, bad := range []string{"", "x", "\x1b[<0;1M", "\x1b[<a;1;2M", "\x1b[<0;0;2M", "\x1b[<0;1;2X"} {
		if _, _, _, _, ok := parseSGRMouse([]byte(bad)); ok {
			t.Fatalf("malformed sequence accepted: %q", bad)
		}
	}
	btn, col, row, rel, ok := parseSGRMouse([]byte("\x1b[<64;12;7M"))
	if !ok || btn != 64 || col != 12 || row != 7 || rel {
		t.Fatalf("parse = (%d,%d,%d,%v,%v)", btn, col, row, rel, ok)
	}
}

func TestCloseAllPreservesDirtyWorktree(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo, base := initStep6Repo(t)
	root := filepath.Join(t.TempDir(), "wtroot")
	wt, err := workspace.CreateWorktree(context.Background(), repo, root, "dirty-keep")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "unsaved.txt"), []byte("keep me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app, _ := newStateTestApp(t, 1, false, 0x02)
	app.dir = repo
	s := addFakeWorkerSession(t, app, "w-9", "worker-9")
	s.Worktree = wt
	s.BaseCommit = base
	app.closeAll()
	if _, err := os.Stat(filepath.Join(wt, "unsaved.txt")); err != nil {
		t.Fatalf("closeAll deleted dirty worktree without confirmation: %v", err)
	}
}
