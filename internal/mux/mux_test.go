package mux

import (
	"strings"
	"testing"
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
	title, state, summary := v.Meta()
	if title != "my-agent" || state != "working" || summary != "" {
		t.Fatalf("got title=%q state=%q summary=%q, want my-agent / working / empty", title, state, summary)
	}

	_, _ = v.Write([]byte("\x1b]7501;state=blocked;summary=approve plan\x1b\\"))
	_, state, summary = v.Meta()
	if state != "blocked" || summary != "approve plan" {
		t.Fatalf("got state=%q summary=%q, want blocked / approve plan", state, summary)
	}
}
