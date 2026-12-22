//go:build linux

package mux

import (
	"fmt"
	"testing"
	"time"
)

func waitHeadless(t *testing.T, h *HeadlessSession, timeout time.Duration, check func(HeadlessStatus) bool) (HeadlessStatus, time.Duration) {
	t.Helper()
	start := time.Now()
	deadline := start.Add(timeout)
	for {
		st := h.Status()
		if check(st) {
			return st, time.Since(start)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for headless state; last=%+v", timeout, st)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func startHeadlessSh(t *testing.T, script string, rows, cols int) *HeadlessSession {
	t.Helper()
	h, err := StartHeadlessSession(HeadlessSpec{
		ID: "run_fixture", Name: "pty_fixture", Role: "worker", Dir: t.TempDir(),
		Argv: []string{"/bin/sh", "-c", script}, Rows: rows, Cols: cols,
	})
	if err != nil {
		t.Fatalf("StartHeadlessSession: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func TestHeadlessBlockedReportedWithinTwoSeconds(t *testing.T) {
	h := startHeadlessSh(t, `printf 'Do you want to proceed?\n'; sleep 10`, 24, 80)
	st, elapsed := waitHeadless(t, h, 2*time.Second, func(s HeadlessStatus) bool {
		return s.State == StateBlocked && s.Source == SignalPTY
	})
	if elapsed >= 2*time.Second {
		t.Fatalf("blocked took %v (want < 2s)", elapsed)
	}
	if st.Rows != 24 || st.Cols != 80 || st.Summary == "" {
		t.Fatalf("unexpected blocked status: %+v", st)
	}
	if err := h.Resize(30, 100); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	if got := h.Status(); got.Rows != 30 || got.Cols != 100 {
		t.Fatalf("resize status = %+v", got)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-h.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("session did not exit after Close")
	}
}

func TestHeadlessHookSignalIdleDebounceUnknownAndExit(t *testing.T) {
	// Hook signal is first-class and immediate.
	hook := startHeadlessSh(t, `printf '\033]7501;state=blocked;summary=needs approval\007'; sleep 10`, 0, 0)
	st, _ := waitHeadless(t, hook, 2*time.Second, func(s HeadlessStatus) bool {
		return s.State == StateBlocked && s.Source == SignalHook && s.Summary == "needs approval"
	})
	if st.Rows != 24 || st.Cols != 80 {
		t.Fatalf("default geometry = %+v", st)
	}
	_ = hook.Close()

	// PTY working marker followed by cleared idle prompt settles to idle after
	// the 3-sample debounce.
	debounce := startHeadlessSh(t, `printf 'esc to interrupt\n'; sleep 0.6; printf '\033[2J\033[H❯ '; sleep 10`, 24, 80)
	waitHeadless(t, debounce, 2*time.Second, func(s HeadlessStatus) bool {
		return s.State == StateWorking && s.Source == SignalPTY
	})
	waitHeadless(t, debounce, 2*time.Second, func(s HeadlessStatus) bool {
		return s.State == StateIdle && s.Source == SignalPTY
	})
	_ = debounce.Close()

	// Unknown output is never guessed as blocked.
	unknown := startHeadlessSh(t, `printf 'custom noisy output\n'; sleep 10`, 24, 80)
	time.Sleep(250 * time.Millisecond)
	if st := unknown.Status(); st.State != StateUnknown || st.Source != SignalNone {
		t.Fatalf("noisy output classified as %+v", st)
	}
	_ = unknown.Close()

	// Process exit code is surfaced truthfully.
	exited := startHeadlessSh(t, `exit 7`, 24, 80)
	waitHeadless(t, exited, 2*time.Second, func(s HeadlessStatus) bool { return s.Exited })
	select {
	case <-exited.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("exit script did not close Done")
	}
	waitHeadless(t, exited, 1*time.Second, func(s HeadlessStatus) bool { return s.ExitCode == 7 })
	if fmt.Sprint(exited.Status().ExitCode) != "7" {
		t.Fatalf("exit code = %+v", exited.Status())
	}
}
