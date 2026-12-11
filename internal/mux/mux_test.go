package mux

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestVTBasicRenderingAndCJKAndAltScreen(t *testing.T) {
	v := NewVT(4, 20)
	_, _ = v.Write([]byte("hello \x1b[32m世界\x1b[0m\r\nline2"))
	snap := v.Snapshot()
	if !strings.Contains(snap.Lines[0], "hello ") || !strings.Contains(snap.Lines[0], "世界") {
		t.Fatalf("unexpected row 0: %q", snap.Lines[0])
	}
	if !strings.Contains(snap.Lines[1], "line2") {
		t.Fatalf("unexpected row 1: %q", snap.Lines[1])
	}

	// Switch to alternate screen, write, then return to main screen.
	_, _ = v.Write([]byte("\x1b[?1049hALT_VIEW\x1b[?1049l"))
	snap = v.Snapshot()
	if !strings.Contains(snap.Lines[0], "hello ") {
		t.Fatalf("main screen not restored after alt screen exit: %q", snap.Lines[0])
	}
}

func TestVTOSC7501StatusAndTitle(t *testing.T) {
	v := NewVT(4, 40)
	_, _ = v.Write([]byte("\x1b]2;my-agent\x07\x1b]7501;working\x07"))
	snap := v.Snapshot()
	if snap.Title != "my-agent" || snap.OSCState != "working" {
		t.Fatalf("got title=%q state=%q, want my-agent / working", snap.Title, snap.OSCState)
	}

	_, _ = v.Write([]byte("\x1b]7501;state=blocked;summary=approve plan\x1b\\"))
	snap = v.Snapshot()
	if snap.OSCState != "blocked" || snap.OSCSummary != "approve plan" {
		t.Fatalf("got state=%q summary=%q, want blocked / approve plan", snap.OSCState, snap.OSCSummary)
	}
}

func TestSessionPTYRunInputAndOSC7501(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("PTY session test requires Linux")
	}
	changed := make(chan struct{}, 32)
	s, err := StartSession("main", "main (sh)", "main", t.TempDir(), []string{"/bin/sh"}, 12, 60, func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer s.Close()

	if err := s.WriteInput([]byte("printf '\\033]7501;state=done;summary=ready\\007READY_MARKER\\n'\n")); err != nil {
		t.Fatalf("WriteInput: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap := s.VT.Snapshot()
		joined := strings.Join(snap.Lines, "\n")
		st, sum := s.Status()
		if strings.Contains(joined, "READY_MARKER") && st == "done" && sum == "ready" {
			if err := s.Resize(20, 80); err != nil {
				t.Fatalf("Resize: %v", err)
			}
			return
		}
		select {
		case <-changed:
		case <-time.After(25 * time.Millisecond):
		}
	}
	st, sum := s.Status()
	t.Fatalf("timed out waiting for PTY output and OSC 7501 status; state=%q summary=%q screen=%q", st, sum, strings.Join(s.VT.Snapshot().Lines, "\n"))
}

func TestMuxTUISplitPaneInteractivePTY(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("interactive mux PTY test requires Linux")
	}
	master, slave, err := openPTY(24, 100)
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	defer master.Close()
	defer slave.Close()

	done := make(chan error, 1)
	go func() {
		done <- Command([]string{"--main", "/bin/sh", "--worker", "api:/bin/sh"}, slave, slave, os.Stderr)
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

	// Wait briefly for TUI startup, type into main terminal, toggle sidebar, move to worker, and quit.
	time.Sleep(150 * time.Millisecond)
	_, _ = master.Write([]byte("echo MUX_MAIN_OK\n"))
	time.Sleep(150 * time.Millisecond)
	_, _ = master.Write([]byte{0x07}) // Ctrl+G -> sidebar
	time.Sleep(80 * time.Millisecond)
	_, _ = master.Write([]byte("j")) // select worker "api"
	time.Sleep(80 * time.Millisecond)
	_, _ = master.Write([]byte("\r")) // focus worker terminal
	time.Sleep(80 * time.Millisecond)
	_, _ = master.Write([]byte{0x11}) // Ctrl+Q -> quit

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("mux.Command returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bean mux to quit on Ctrl+Q")
	}
	_ = slave.Close()
	_ = master.Close()
	screen := <-outputCh
	for _, want := range []string{"SESSIONS", "main (sh)", "api", "MUX_MAIN_OK"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("expected %q in rendered TUI output", want)
		}
	}
}

func TestMuxCommandRejectsInvalidArgsAndNonTTY(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux mux CLI test requires Linux")
	}
	var out, diag strings.Builder
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown flag", []string{"--bogus"}, "unknown bean mux argument"},
		{"missing main value", []string{"--main"}, "--main requires a command"},
		{"missing worker value", []string{"--worker"}, "--worker requires NAME:COMMAND"},
		{"malformed worker", []string{"--worker", "onlyname"}, "NAME:COMMAND"},
		{"empty worker name", []string{"--worker", ":/bin/sh"}, "NAME:COMMAND"},
		{"non-tty", nil, "interactive terminal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Command(tc.args, nil, &out, &diag)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Command(%v) err = %v, want substring %q", tc.args, err, tc.want)
			}
		})
	}
	if _, err := StartSession("bad", "bad", "worker", t.TempDir(), []string{"/nonexistent/bean-mux-cli"}, 10, 40, nil); err == nil {
		t.Fatal("StartSession accepted nonexistent executable")
	}
}

