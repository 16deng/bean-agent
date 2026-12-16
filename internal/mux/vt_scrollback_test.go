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
	// Exceed the cap by more than three compaction batches so the head-index
	// compaction path runs repeatedly before assertions.
	const total = maxScrollbackLines + 3*historyCompactBatch + 10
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
	// New output that pushes out the oldest retained line keeps the scrolled
	// view pinned at the oldest available content across a compaction boundary.
	_, _ = v.Write([]byte("\r\nL_FINAL"))
	wantNext := fmt.Sprintf("L%04d", total-maxScrollbackLines)
	if got := strings.TrimSpace(vtLineTexts(v.SnapshotView())[0]); got != wantNext {
		t.Fatalf("anchored oldest line after trim = %q, want %q", got, wantNext)
	}
	if v.ScrollOffset() != maxScrollbackLines {
		t.Fatalf("scroll offset after trim = %d, want %d", v.ScrollOffset(), maxScrollbackLines)
	}
	v.ScrollToBottom()
	if got := strings.Join(vtLineTexts(v.SnapshotView()), "|"); !strings.Contains(got, "L_FINAL") {
		t.Fatalf("live view after trim = %q, want to contain L_FINAL", got)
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

func TestVTScrollbackEdgeCases(t *testing.T) {
	v := NewVT(2, 10)
	_, _ = v.Write([]byte("中文AB\r\nsecond\r\nthird"))
	if v.ScrollbackLen() != 1 {
		t.Fatalf("scrollback len = %d, want 1", v.ScrollbackLen())
	}
	v.ScrollToTop()
	if got := strings.TrimRight(v.SnapshotView().Lines[0], " "); got != "中文AB" {
		t.Fatalf("wide history line = %q, want 中文AB", got)
	}
	v.Resize(2, 5)
	if got := strings.TrimRight(v.SnapshotView().Lines[0], " "); got != "中文A" {
		t.Fatalf("cols=5 wide history line = %q, want 中文A", got)
	}
	v.Resize(2, 3)
	if got := strings.TrimRight(v.SnapshotView().Lines[0], " "); got != "中" {
		t.Fatalf("cols=3 wide history line = %q, want 中", got)
	}

	// CSI 2J clears live content without discarding saved history.
	before := v.ScrollbackLen()
	_, _ = v.Write([]byte("\x1b[2J"))
	if before == 0 || v.ScrollbackLen() != before {
		t.Fatalf("CSI 2J should preserve history: before=%d after=%d", before, v.ScrollbackLen())
	}

	// Scrolling a partial DECSTBM region must not add main-screen history.
	region := NewVT(3, 20)
	_, _ = region.Write([]byte("a\r\nb\r\nc\r\nd\r\ne"))
	h := region.ScrollbackLen()
	if h == 0 {
		t.Fatal("expected initial history for region test")
	}
	_, _ = region.Write([]byte("\x1b[2;3r\x1b[S"))
	if region.ScrollbackLen() != h {
		t.Fatalf("partial scroll region changed history: before=%d after=%d", h, region.ScrollbackLen())
	}
	_, _ = region.Write([]byte("\x1b[r\x1b[2S"))
	if region.ScrollbackLen() != h+2 {
		t.Fatalf("full-screen scroll after region reset should add 2 history lines, got %d want %d", region.ScrollbackLen(), h+2)
	}
}
