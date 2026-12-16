package mux

import (
	"fmt"
	"strings"
	"testing"
)

func vtLineTexts(snap VTSnapshot) []string {
	out := make([]string, len(snap.Lines))
	for i, line := range snap.Lines {
		out[i] = strings.TrimRight(line, " ")
	}
	return out
}

func TestVTScrollbackHistoryViewAndAnchoring(t *testing.T) {
	v := NewVT(3, 10)
	_, _ = v.Write([]byte("L1\r\nL2\r\nL3\r\nL4\r\nL5"))

	live := v.Snapshot()
	if got := vtLineTexts(live); strings.Join(got, "|") != "L3|L4|L5" {
		t.Fatalf("live screen = %q, want L3|L4|L5", got)
	}
	if live.Scrollback != 2 || live.ScrollOffset != 0 || live.AltScreen || !live.ShowCursor {
		t.Fatalf("unexpected live snapshot metadata: %+v", live)
	}
	if v.ScrollbackLen() != 2 || v.ScrollOffset() != 0 {
		t.Fatalf("scrollback len/offset = %d/%d, want 2/0", v.ScrollbackLen(), v.ScrollOffset())
	}

	// Scroll back one line and one page: the rendered view uses history + grid.
	if off := v.ScrollBy(1); off != 1 {
		t.Fatalf("ScrollBy(1) = %d, want 1", off)
	}
	view := v.SnapshotView()
	if got := vtLineTexts(view); strings.Join(got, "|") != "L2|L3|L4" {
		t.Fatalf("offset 1 view = %q, want L2|L3|L4", got)
	}
	if view.ScrollOffset != 1 || view.ShowCursor {
		t.Fatalf("scrolled snapshot should hide cursor and report offset 1: %+v", view)
	}
	if got := vtLineTexts(v.Snapshot()); strings.Join(got, "|") != "L3|L4|L5" {
		t.Fatalf("Snapshot() must stay live while scrolled, got %q", got)
	}
	if off := v.ScrollBy(1); off != 2 {
		t.Fatalf("ScrollBy(1) = %d, want 2", off)
	}
	if got := vtLineTexts(v.SnapshotView()); strings.Join(got, "|") != "L1|L2|L3" {
		t.Fatalf("offset 2 view = %q, want L1|L2|L3", got)
	}
	if off := v.ScrollBy(10); off != 2 {
		t.Fatalf("ScrollBy beyond top = %d, want clamp to 2", off)
	}

	// New output while scrolled keeps the viewed content anchored.
	_, _ = v.Write([]byte("\r\nL6"))
	if got := vtLineTexts(v.SnapshotView()); strings.Join(got, "|") != "L1|L2|L3" {
		t.Fatalf("anchored view after new output = %q, want L1|L2|L3", got)
	}
	if v.ScrollOffset() != 3 || v.ScrollbackLen() != 3 {
		t.Fatalf("offset/len after new output = %d/%d, want 3/3", v.ScrollOffset(), v.ScrollbackLen())
	}
	v.ScrollToBottom()
	if got := vtLineTexts(v.SnapshotView()); strings.Join(got, "|") != "L4|L5|L6" {
		t.Fatalf("live view after ScrollToBottom = %q, want L4|L5|L6", got)
	}
	if off := v.ScrollToTop(); off != 3 {
		t.Fatalf("ScrollToTop = %d, want 3", off)
	}

	// Alternate screen has no scrollback of its own and resets the view.
	_, _ = v.Write([]byte("\x1b[?1049hALT"))
	if !v.InAltScreen() || v.ScrollbackLen() != 0 || v.ScrollOffset() != 0 {
		t.Fatalf("alt screen should not expose scrollback: alt=%v len=%d off=%d", v.InAltScreen(), v.ScrollbackLen(), v.ScrollOffset())
	}
	alt := v.SnapshotView()
	if !alt.AltScreen || !strings.Contains(alt.Lines[0], "ALT") {
		t.Fatalf("alt snapshot = %+v", alt)
	}
	if off := v.ScrollBy(5); off != 0 {
		t.Fatalf("ScrollBy in alt = %d, want 0", off)
	}
	_, _ = v.Write([]byte("\x1b[?1049l"))
	if v.InAltScreen() || v.ScrollbackLen() != 3 || v.ScrollOffset() != 0 {
		t.Fatalf("main screen after alt exit: alt=%v len=%d off=%d", v.InAltScreen(), v.ScrollbackLen(), v.ScrollOffset())
	}
	if got := vtLineTexts(v.SnapshotView()); strings.Join(got, "|") != "L4|L5|L6" {
		t.Fatalf("main restored = %q, want L4|L5|L6", got)
	}

	// Narrower columns clip history rows safely.
	v.ScrollToTop()
	v.Resize(3, 4)
	if got := vtLineTexts(v.SnapshotView()); got[0] != "L1" || got[1] != "L2" || got[2] != "L3" {
		t.Fatalf("narrow history view = %q, want clipped L1|L2|L3", got)
	}
}

func TestVTScrollbackCapClearAndReset(t *testing.T) {
	v := NewVT(2, 10)
	var sb strings.Builder
	const total = maxScrollbackLines + 10
	for i := 0; i < total; i++ {
		fmt.Fprintf(&sb, "L%04d\r\n", i)
	}
	_, _ = v.Write([]byte(sb.String()))
	if v.ScrollbackLen() != maxScrollbackLines {
		t.Fatalf("history length = %d, want capped %d", v.ScrollbackLen(), maxScrollbackLines)
	}
	v.ScrollToTop()
	top := vtLineTexts(v.SnapshotView())
	// total trailing newlines scroll total-1 lines; the oldest retained line is index (total-1)-maxScrollbackLines.
	wantOldest := fmt.Sprintf("L%04d", total-1-maxScrollbackLines)
	if strings.TrimSpace(top[0]) != wantOldest {
		t.Fatalf("oldest retained line = %q, want %q", strings.TrimSpace(top[0]), wantOldest)
	}

	// CSI 3J clears saved lines and returns to live output.
	_, _ = v.Write([]byte("\x1b[3J"))
	if v.ScrollbackLen() != 0 || v.ScrollOffset() != 0 {
		t.Fatalf("CSI 3J should clear history: len=%d off=%d", v.ScrollbackLen(), v.ScrollOffset())
	}
	_, _ = v.Write([]byte("A1\r\nA2\r\nA3"))
	if v.ScrollbackLen() == 0 {
		t.Fatal("expected new history after scrolling again")
	}
	// RIS (ESC c) resets screen and scrollback.
	_, _ = v.Write([]byte("\x1bc"))
	if v.ScrollbackLen() != 0 || v.ScrollOffset() != 0 {
		t.Fatalf("RIS should reset scrollback: len=%d off=%d", v.ScrollbackLen(), v.ScrollOffset())
	}
	_, _ = v.Write([]byte("B1\r\nB2\r\nB3\r\nB4"))
	if v.ScrollbackLen() == 0 {
		t.Fatal("main screen should still record scrollback after RIS")
	}
}
