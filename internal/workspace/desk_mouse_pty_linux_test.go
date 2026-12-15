//go:build linux

package workspace

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func openMouseTestPTY(t *testing.T, cols, rows uint16) (master, slave *os.File) {
	t.Helper()
	mfd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("open /dev/ptmx unavailable: %v", err)
	}
	if err := unix.IoctlSetPointerInt(mfd, unix.TIOCSPTLCK, 0); err != nil {
		_ = unix.Close(mfd)
		t.Fatalf("unlock pty: %v", err)
	}
	n, err := unix.IoctlGetInt(mfd, unix.TIOCGPTN)
	if err != nil {
		_ = unix.Close(mfd)
		t.Fatalf("pty number: %v", err)
	}
	sfd, err := unix.Open(fmt.Sprintf("/dev/pts/%d", n), unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = unix.Close(mfd)
		t.Fatalf("open slave pty: %v", err)
	}
	ws := &unix.Winsize{Row: rows, Col: cols}
	if err := unix.IoctlSetWinsize(mfd, unix.TIOCSWINSZ, ws); err != nil {
		_ = unix.Close(mfd)
		_ = unix.Close(sfd)
		t.Fatalf("set winsize: %v", err)
	}
	master = os.NewFile(uintptr(mfd), "/dev/ptmx")
	slave = os.NewFile(uintptr(sfd), fmt.Sprintf("/dev/pts/%d", n))
	t.Cleanup(func() {
		_ = master.Close()
		_ = slave.Close()
	})
	return master, slave
}

type mousePTYCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *mousePTYCapture) start(r *os.File) {
	go func() {
		tmp := make([]byte, 4096)
		for {
			n, err := r.Read(tmp)
			if n > 0 {
				c.mu.Lock()
				c.buf.Write(tmp[:n])
				c.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
}

func (c *mousePTYCapture) snapshot() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (c *mousePTYCapture) reset() {
	c.mu.Lock()
	c.buf.Reset()
	c.mu.Unlock()
}

func (c *mousePTYCapture) waitFor(t *testing.T, substr string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		s := c.snapshot()
		if strings.Contains(s, substr) {
			return s
		}
		time.Sleep(15 * time.Millisecond)
	}
	s := c.snapshot()
	t.Fatalf("timed out waiting for %q in PTY output (tail: %q)", substr, s[max(0, len(s)-400):])
	return ""
}

func TestDeskMouseDisabledByEnvPTY(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("BEAN_NO_MOUSE", "1")
	dir := t.TempDir()
	store := Store{Dir: dir}
	if err := atomicJSON(dir, store.statePath(), State{Version: 1, Repository: dir, Config: Config{Main: "codex"}}); err != nil {
		t.Fatal(err)
	}
	master, slave := openMouseTestPTY(t, 80, 24)
	cap := &mousePTYCapture{}
	cap.start(master)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- store.desk(ctx, slave, slave) }()

	cap.waitFor(t, "Talk to codex", 3*time.Second)
	_, _ = master.Write([]byte{0x03})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("desk error: %v", err)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("desk did not exit")
	}
	time.Sleep(50 * time.Millisecond)
	out := cap.snapshot()
	if strings.Contains(out, deskMouseEnable) {
		t.Fatalf("BEAN_NO_MOUSE=1 must not emit mouse enable sequence")
	}
}

func TestDeskMouseAndEnhancedPalettePTY(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("BEAN_NO_MOUSE", "")
	dir := t.TempDir()
	store := Store{Dir: dir}

	modelScript := filepath.Join(dir, "list-models.sh")
	if err := os.WriteFile(modelScript, []byte("#!/bin/sh\nprintf 'model-alpha\\nmodel-beta\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}

	var longLines []string
	for i := 1; i <= 30; i++ {
		longLines = append(longLines, fmt.Sprintf("detail-line-%02d", i))
	}
	st := State{
		Version:    1,
		Repository: dir,
		Config: Config{
			Main: "codex",
			Agents: map[string]Agent{
				"codex":   {Kind: "command", Command: "/bin/true"},
				"builder": {Kind: "command", Command: "/bin/true", ModelFlag: "--model", ModelsArgv: []string{"/bin/sh", modelScript}},
			},
		},
		Discussion: []Discussion{
			{Role: "user", Text: strings.Join(longLines, "\n")},
		},
	}
	if err := atomicJSON(dir, store.statePath(), st); err != nil {
		t.Fatal(err)
	}

	master, slave := openMouseTestPTY(t, 80, 24)
	cap := &mousePTYCapture{}
	cap.start(master)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- store.desk(ctx, slave, slave) }()

	// 1. Mouse enable sequence emitted on start.
	cap.waitFor(t, deskMouseEnable, 3*time.Second)
	cap.waitFor(t, "Talk to codex", 3*time.Second)

	// 2. Malformed & truncated SGR sequences must not leak into composer draft or block Ctrl+P.
	_, _ = master.Write([]byte("draft-ok"))
	cap.waitFor(t, "draft-ok", 3*time.Second)
	_, _ = master.Write([]byte("\x1b[<0;;2M\x1b[<99;1"))
	time.Sleep(80 * time.Millisecond)

	// 3. Ctrl+P: query models on agent without models_argv -> shows error, keeps draft, no crash.
	cap.reset()
	_, _ = master.Write([]byte{0x10}) // Ctrl+P
	cap.waitFor(t, "Go to / Command", 3*time.Second)
	_, _ = master.Write([]byte("select model: codex\r"))
	cap.waitFor(t, "no model-listing command configured", 3*time.Second)

	// 4. Clear filter with Esc, then filter "use main: builder" and switch main agent.
	_, _ = master.Write([]byte{0x1b}) // clear filter
	cap.reset()
	_, _ = master.Write([]byte("use main: builder\r"))
	cap.waitFor(t, "Main Agent switched to builder", 3*time.Second)
	updated, err := store.read()
	if err != nil || updated.Config.Main != "builder" {
		t.Fatalf("expected main agent switched to builder, got %+v err=%v", updated.Config.Main, err)
	}
	// Draft must still be intact after switching main agent.
	cap.waitFor(t, "draft-ok", 3*time.Second)

	// 5. Ctrl+P: query models on builder and select "model-beta".
	cap.reset()
	_, _ = master.Write([]byte{0x10})
	cap.waitFor(t, "Go to / Command", 3*time.Second)
	_, _ = master.Write([]byte("select model: builder\r"))
	cap.waitFor(t, "Select model for builder", 3*time.Second)
	cap.reset()
	_, _ = master.Write([]byte("model-beta\r"))
	cap.waitFor(t, "Model for builder set to model-beta", 3*time.Second)
	updated, err = store.read()
	if err != nil || updated.Config.Agents["builder"].Model != "model-beta" {
		t.Fatalf("expected builder model set to model-beta, got %+v err=%v", updated.Config.Agents["builder"], err)
	}

	// 6. Leave composer (Ctrl+G) to browse Discussion list, click row 5 (the long entry) to open detail,
	// then scroll down with SGR wheel event (button 65) and verify lower lines appear.
	cap.reset()
	_, _ = master.Write([]byte{0x07}) // Ctrl+G -> browse Discussion
	cap.waitFor(t, "detail-line-01", 3*time.Second)
	cap.reset()
	// Row 4 is "Talk to builder", Row 5 is the discussion entry.
	_, _ = master.Write([]byte("\x1b[<0;10;5M\x1b[<0;10;5m"))
	cap.waitFor(t, "detail-line-18", 3*time.Second)
	cap.reset()
	// Wheel down 3 times (9 lines) to bring detail-line-27 into view.
	_, _ = master.Write([]byte("\x1b[<65;10;8M\x1b[<65;10;8M\x1b[<65;10;8M"))
	cap.waitFor(t, "detail-line-27", 3*time.Second)

	// 7. Click "Inbox" tab at row 2, col 32 -> switches to Inbox page.
	cap.reset()
	_, _ = master.Write([]byte("\x1b[<0;32;2M\x1b[<0;32;2m"))
	cap.waitFor(t, "[Inbox]", 3*time.Second)

	// 8. Exit with Ctrl+C and verify paired mouse disable sequence.
	cap.reset()
	_, _ = master.Write([]byte{0x03})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("desk exited with error: %v", err)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("desk did not exit on Ctrl+C")
	}
	time.Sleep(50 * time.Millisecond)
	if !strings.Contains(cap.snapshot(), deskMouseDisable) {
		t.Fatalf("expected paired mouse disable sequence on exit")
	}
}
