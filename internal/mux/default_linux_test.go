//go:build linux

package mux

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain lets the test binary act as the `bean` CLI when the auto-daemon
// path re-execs os.Executable() in the default-mode integration test.
func TestMain(m *testing.M) {
	if os.Getenv("BEAN_MUX_TEST_DAEMON_HELPER") == "1" && len(os.Args) > 2 && os.Args[1] == "mux" {
		if err := Command(os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestMuxQuitGuardAndDaemonDetachKey(t *testing.T) {
	app := &muxApp{focus: focusSidebar}
	if app.handleInput([]byte{0x11}) {
		t.Fatal("single Ctrl+Q must not quit foreground mux")
	}
	if app.quitArmed != 0x11 {
		t.Fatal("first Ctrl+Q should arm quit confirmation")
	}
	if app.handleInput([]byte("j")) {
		t.Fatal("navigation key after Ctrl+Q should not quit")
	}
	if app.quitArmed != 0 {
		t.Fatal("any other key should cancel armed quit")
	}
	if app.handleInput([]byte{0x11}) {
		t.Fatal("first Ctrl+Q after cancel must not quit")
	}
	if app.handleInput([]byte("q")) {
		t.Fatal("sidebar q must not confirm a Ctrl+Q armed quit")
	}
	if app.quitArmed != 'q' {
		t.Fatalf("q should arm its own confirmation, got %q", app.quitArmed)
	}
	if !app.handleInput([]byte("q")) {
		t.Fatal("second consecutive q should quit")
	}

	app = &muxApp{focus: focusSidebar}
	if app.handleInput([]byte("q")) {
		t.Fatal("single sidebar q must not quit")
	}
	if app.handleInput([]byte{0x11}) {
		t.Fatal("Ctrl+Q must not confirm a q armed quit")
	}
	if app.quitArmed != 0x11 {
		t.Fatalf("Ctrl+Q should arm its own confirmation, got %q", app.quitArmed)
	}
	if !app.handleInput([]byte{0x11}) {
		t.Fatal("second consecutive Ctrl+Q should quit")
	}

	app = &muxApp{focus: focusSidebar, daemonMode: true}
	if app.handleInput([]byte{0x11}) {
		t.Fatal("Ctrl+Q in daemon/attached mode must not quit or stop the daemon")
	}
	if !app.detachRequested || app.quitArmed != 0 {
		t.Fatalf("Ctrl+Q in daemon/attached mode should only request detach: detached=%v armed=%q", app.detachRequested, app.quitArmed)
	}
}

func TestMuxDaemonAttachResetsArmedQuit(t *testing.T) {
	daemonDir := filepath.Join(t.TempDir(), "muxd")
	t.Setenv(daemonDirEnv, daemonDir)
	d, err := StartDaemon(DaemonOptions{Name: "armed-reset-test", Dir: t.TempDir(), MainCmd: "/bin/sh"})
	if err != nil {
		t.Fatalf("StartDaemon: %v", err)
	}
	t.Cleanup(func() { d.Close() })

	first, err := DialDaemonClient(d.SocketPath(), 24, 100)
	if err != nil {
		t.Fatalf("dial first client: %v", err)
	}
	if err := first.SendInput([]byte{0x02, 's'}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	if err := first.SendInput([]byte("q")); err != nil {
		t.Fatal(err)
	}
	waitForRenderContaining(t, first, "press q again", 2*time.Second)
	// Abrupt disconnect (like a dropped SSH session) must not leave the daemon
	// holding a half-armed quit confirmation for the next client.
	_ = first.Close()
	time.Sleep(120 * time.Millisecond)

	second, err := DialDaemonClient(d.SocketPath(), 24, 100)
	if err != nil {
		t.Fatalf("dial second client: %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if err := second.SendInput([]byte("q")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if _, err := queryDaemonInfo(d.SocketPath()); err != nil {
		t.Fatalf("single q after reconnect must not stop daemon: %v", err)
	}

	if err := second.SendInput([]byte("q")); err != nil {
		t.Fatal(err)
	}
	stopped := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		typ, _, readErr := second.ReadFrame(500 * time.Millisecond)
		if readErr != nil {
			break
		}
		if typ == frameClosed {
			stopped = true
			break
		}
	}
	if !stopped {
		t.Fatal("second consecutive q after reconnect should stop daemon")
	}
}

func TestDaemonLaunchArgsForwardOptions(t *testing.T) {
	args := daemonLaunchArgs(DaemonOptions{
		Name:          "demo",
		Dir:           "/tmp/demo",
		HarnessesPath: "/tmp/harnesses.json",
		MainCmd:       "codex",
		Workers:       []rawWorkerSpec{{name: "api", spec: "claude --flag"}},
	})
	want := []string{"mux", "daemon", "--name", "demo", "--dir", "/tmp/demo", "--harnesses", "/tmp/harnesses.json", "--main", "codex", "--worker", "api:claude --flag"}
	if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("daemonLaunchArgs = %q, want %q", args, want)
	}
}

func TestMuxDefaultRefusesAnotherProjectsDaemon(t *testing.T) {
	daemonDir := filepath.Join(t.TempDir(), "muxd")
	t.Setenv(daemonDirEnv, daemonDir)
	dirA, dirB := t.TempDir(), t.TempDir()
	d, err := StartDaemon(DaemonOptions{Name: "shared-mux-test", Dir: dirA, MainCmd: "/bin/sh"})
	if err != nil {
		t.Fatalf("StartDaemon: %v", err)
	}
	t.Cleanup(func() { d.Close() })

	err = runDefaultAttached("shared-mux-test", dirB, DaemonOptions{Name: "shared-mux-test", Dir: dirB}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "another directory") {
		t.Fatalf("expected another-directory rejection, got %v", err)
	}
}

type muxTestPTY struct {
	master   *os.File
	slave    *os.File
	mu       sync.Mutex
	screen   strings.Builder
	readDone chan struct{}
}

func newMuxTestPTY(t *testing.T, rows, cols int) *muxTestPTY {
	t.Helper()
	master, slave, err := openPTY(rows, cols)
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	p := &muxTestPTY{master: master, slave: slave, readDone: make(chan struct{})}
	go func() {
		defer close(p.readDone)
		var buf [4096]byte
		for {
			n, rerr := master.Read(buf[:])
			if n > 0 {
				p.mu.Lock()
				p.screen.Write(buf[:n])
				p.mu.Unlock()
			}
			if rerr != nil {
				return
			}
		}
	}()
	return p
}

func (p *muxTestPTY) wait(substr string, timeout time.Duration) string {
	deadline := time.Now().Add(timeout)
	for {
		p.mu.Lock()
		s := p.screen.String()
		p.mu.Unlock()
		if strings.Contains(s, substr) || time.Now().After(deadline) {
			return s
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (p *muxTestPTY) reset() {
	p.mu.Lock()
	p.screen.Reset()
	p.mu.Unlock()
}

func (p *muxTestPTY) close() {
	_ = p.master.Close()
	_ = p.slave.Close()
	<-p.readDone
}

func testTail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func TestMuxDefaultAutoStartsDaemonAndKeepsSessionsAcrossDetach(t *testing.T) {
	daemonDir := filepath.Join(t.TempDir(), "muxd")
	t.Setenv(daemonDirEnv, daemonDir)
	t.Setenv("BEAN_MUX_TEST_DAEMON_HELPER", "1")
	workDir := t.TempDir()
	absDir, err := filepath.Abs(workDir)
	if err != nil {
		t.Fatal(err)
	}
	name := sanitizeDaemonName(filepath.Base(absDir))
	t.Cleanup(func() { _ = StopDaemon(name) })

	startCommand := func(p *muxTestPTY) chan error {
		done := make(chan error, 1)
		go func() {
			done <- Command([]string{"--dir", workDir, "--main", "/bin/sh"}, p.slave, p.slave, os.Stderr)
		}()
		return done
	}

	// 1. Default `bean mux` starts a detached daemon and attaches to it.
	p1 := newMuxTestPTY(t, 24, 100)
	done := startCommand(p1)
	if got := p1.wait("SESSIONS", 8*time.Second); !strings.Contains(got, "SESSIONS") {
		p1.close()
		t.Fatalf("default bean mux did not appear after auto-starting daemon; screen tail=%q", testTail(got, 400))
	}
	items, err := ListDaemons()
	if err != nil || len(items) != 1 || items[0].Name != name || !items[0].Attached || items[0].Sessions != 1 || !sameDirectory(items[0].Dir, absDir) {
		p1.close()
		t.Fatalf("unexpected daemons after auto-start: %+v err=%v", items, err)
	}
	_, _ = p1.master.Write([]byte("echo FIRST_RUN_$((40+2))\n"))
	if got := p1.wait("FIRST_RUN_42", 4*time.Second); !strings.Contains(got, "FIRST_RUN_42") {
		p1.close()
		t.Fatalf("session output not rendered; screen tail=%q", testTail(got, 400))
	}

	// 2. Ctrl+Q detaches the client but keeps daemon and live session running.
	_, _ = p1.master.Write([]byte{0x11})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Ctrl+Q detach returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		p1.close()
		t.Fatal("timed out waiting for Ctrl+Q detach")
	}
	p1.close()
	items, err = ListDaemons()
	if err != nil || len(items) != 1 || items[0].Attached || items[0].Sessions != 1 {
		t.Fatalf("daemon/session not kept after Ctrl+Q detach: %+v err=%v", items, err)
	}

	// 3. A second default `bean mux` from a fresh terminal re-attaches to the same daemon.
	p2 := newMuxTestPTY(t, 24, 100)
	done = startCommand(p2)
	reAttached := false
	attachDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(attachDeadline) {
		items, err = ListDaemons()
		if err == nil && len(items) == 1 && items[0].Attached {
			reAttached = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !reAttached {
		p2.close()
		t.Fatalf("second bean mux did not re-attach to existing daemon; daemons=%+v err=%v", items, err)
	}
	time.Sleep(100 * time.Millisecond)
	p2.reset()
	_, _ = p2.master.Write([]byte("echo SAME_SESSION_$((6*7))\n"))
	if got := p2.wait("SAME_SESSION_42", 4*time.Second); !strings.Contains(got, "SAME_SESSION_42") {
		p2.close()
		t.Fatalf("re-attached session output not rendered; screen tail=%q", testTail(got, 400))
	}

	// 4. Simulate closing the terminal window: client goes away, daemon keeps the session.
	p2.close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("terminal close returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for client to exit after terminal close")
	}
	items, err = ListDaemons()
	if err != nil || len(items) != 1 || items[0].Attached || items[0].Sessions != 1 {
		t.Fatalf("daemon/session not kept after terminal close: %+v err=%v", items, err)
	}
	probe, err := DialDaemonClient(items[0].Socket, 24, 100)
	if err != nil {
		t.Fatalf("dial surviving daemon: %v", err)
	}
	if err := probe.SendInput([]byte("echo TERMINAL_CLOSE_SURVIVED_$((21*2))\n")); err != nil {
		t.Fatal(err)
	}
	waitForRenderContaining(t, probe, "TERMINAL_CLOSE_SURVIVED_42", 4*time.Second)
	_ = probe.Detach()
	_ = probe.Close()

	if err := StopDaemon(name); err != nil {
		t.Fatalf("StopDaemon: %v", err)
	}
}
