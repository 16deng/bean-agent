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

func openApplyTestPTY(t *testing.T, cols, rows uint16) (master, slave *os.File) {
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

type applyPTYCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *applyPTYCapture) start(r *os.File) {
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

func (c *applyPTYCapture) reset() {
	c.mu.Lock()
	c.buf.Reset()
	c.mu.Unlock()
}

func (c *applyPTYCapture) waitFor(t *testing.T, substr string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		s := c.buf.String()
		c.mu.Unlock()
		if strings.Contains(s, substr) {
			return s
		}
		time.Sleep(15 * time.Millisecond)
	}
	c.mu.Lock()
	s := c.buf.String()
	c.mu.Unlock()
	t.Fatalf("timed out waiting for %q in PTY output (tail: %q)", substr, s[max(0, len(s)-400):])
	return ""
}

func TestDeskAcceptThenApplyPatchPTY(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	store, repo, _, _ := setupApplyFixture(t, false)

	master, slave := openApplyTestPTY(t, 80, 24)
	cap := &applyPTYCapture{}
	cap.start(master)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- store.desk(ctx, slave, slave) }()

	cap.waitFor(t, "Talk to codex", 3*time.Second)

	// Open Inbox via Ctrl+P menu (down twice -> Inbox -> Enter).
	cap.reset()
	_, _ = master.Write([]byte{0x10})
	cap.waitFor(t, "Go to", 3*time.Second)
	_, _ = master.Write([]byte("\x1b[B\x1b[B\r"))
	cap.waitFor(t, "Accept delivery", 3*time.Second)

	// Open delivery detail -> unaccepted delivery must NOT apply on 'g'.
	cap.reset()
	_, _ = master.Write([]byte{'\r'})
	cap.waitFor(t, "a Accept", 3*time.Second)
	_, _ = master.Write([]byte{'g'})
	time.Sleep(80 * time.Millisecond)
	if got, err := os.ReadFile(filepath.Join(repo, "greeting.txt")); err != nil || string(got) != "hello old\n" {
		t.Fatalf("unaccepted delivery applied on 'g': %q err=%v", got, err)
	}

	// Accept delivery ('a' -> 'y') -> stays on detail with apply actions enabled.
	cap.reset()
	_, _ = master.Write([]byte{'a'})
	cap.waitFor(t, "Accept delivery #1?", 3*time.Second)
	cap.reset()
	_, _ = master.Write([]byte{'y'})
	cap.waitFor(t, "g Apply to worktree", 3*time.Second)

	// Press 'g' -> check passes and opens apply confirmation; press 'y' -> applies patch.
	cap.reset()
	_, _ = master.Write([]byte{'g'})
	cap.waitFor(t, "Apply accepted delivery #1 to current worktree?", 3*time.Second)
	cap.reset()
	_, _ = master.Write([]byte{'y'})
	cap.waitFor(t, "Applied #1 to", 3*time.Second)

	got, err := os.ReadFile(filepath.Join(repo, "greeting.txt"))
	if err != nil || string(got) != "hello applied\n" {
		t.Fatalf("expected applied file content in worktree, got %q err=%v", got, err)
	}

	// Clean exit with Ctrl+C.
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
}
