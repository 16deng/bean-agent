//go:build linux

package mux

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMuxTerminalScrollbackKeys(t *testing.T) {
	vt := NewVT(5, 30)
	var sb strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&sb, "row%02d\r\n", i)
	}
	_, _ = vt.Write([]byte(sb.String()))
	h := vt.ScrollbackLen()
	if h == 0 {
		t.Fatal("expected scrollback history after writing 30 lines into 5 rows")
	}
	sess := &Session{ID: "main", Name: "main", VT: vt}
	app := &muxApp{rows: 12, cols: 40, sessions: []*Session{sess}, selected: 0, focus: focusTerminal}
	page := 10 // rows 12 -> paneRows 11 -> page 10

	if !app.handleTerminalScrollLocked(sess, []byte(seqPageUp)) {
		t.Fatal("PageUp with history should be consumed")
	}
	if got, want := vt.ScrollOffset(), min(h, page); got != want {
		t.Fatalf("after PageUp offset=%d, want %d", got, want)
	}
	if !app.handleTerminalScrollLocked(sess, []byte(seqShiftPageUp)) {
		t.Fatal("Shift+PageUp with history should be consumed")
	}
	if got, want := vt.ScrollOffset(), min(h, 2*page); got != want {
		t.Fatalf("after Shift+PageUp offset=%d, want %d", got, want)
	}
	before := vt.ScrollOffset()
	if !app.handleTerminalScrollLocked(sess, []byte(seqArrowUp)) || vt.ScrollOffset() != before+1 {
		t.Fatalf("ArrowUp should scroll one older line: %d -> %d", before, vt.ScrollOffset())
	}
	before = vt.ScrollOffset()
	if !app.handleTerminalScrollLocked(sess, []byte(seqArrowDown)) || vt.ScrollOffset() != before-1 {
		t.Fatalf("ArrowDown should scroll one newer line: %d -> %d", before, vt.ScrollOffset())
	}
	if !app.handleTerminalScrollLocked(sess, []byte(seqHome)) || vt.ScrollOffset() != h {
		t.Fatalf("Home should jump to oldest line: offset=%d want %d", vt.ScrollOffset(), h)
	}
	if !app.handleTerminalScrollLocked(sess, []byte(seqEnd)) || vt.ScrollOffset() != 0 {
		t.Fatalf("End should return live: offset=%d", vt.ScrollOffset())
	}
	if app.handleTerminalScrollLocked(sess, []byte(seqPageDown)) {
		t.Fatal("PageDown at live output should be forwarded, not consumed")
	}

	// PageDown scrolls back toward live output and clamps at 0.
	app.handleTerminalScrollLocked(sess, []byte(seqShiftPageUp))
	before = vt.ScrollOffset()
	if !app.handleTerminalScrollLocked(sess, []byte(seqPageDown)) {
		t.Fatal("PageDown while scrolled should be consumed")
	}
	if got, want := vt.ScrollOffset(), max(0, before-page); got != want {
		t.Fatalf("after PageDown offset=%d, want %d", got, want)
	}

	// Esc exits scrollback without forwarding to the session.
	app.handleTerminalScrollLocked(sess, []byte(seqPageUp))
	if !app.handleTerminalScrollLocked(sess, []byte("\x1b")) || vt.ScrollOffset() != 0 {
		t.Fatalf("Esc should return to live: consumed=%v offset=%d", true, vt.ScrollOffset())
	}
	// Other input exits scrollback and falls through to the session.
	app.handleTerminalScrollLocked(sess, []byte(seqPageUp))
	if app.handleTerminalScrollLocked(sess, []byte("x")) {
		t.Fatal("typing while scrolled should exit scrollback and forward key")
	}
	if vt.ScrollOffset() != 0 {
		t.Fatalf("typing should reset scrollback, offset=%d", vt.ScrollOffset())
	}

	// Alternate screen and history-free sessions do not consume PageUp.
	empty := &Session{ID: "empty", Name: "empty", VT: NewVT(3, 20)}
	if app.handleTerminalScrollLocked(empty, []byte(seqPageUp)) {
		t.Fatal("PageUp without history must be forwarded")
	}
	_, _ = vt.Write([]byte("\x1b[?1049h"))
	if app.handleTerminalScrollLocked(sess, []byte(seqPageUp)) {
		t.Fatal("PageUp on alternate screen must be forwarded to the app")
	}
}

func TestMuxTerminalScrollbackLiveIntegration(t *testing.T) {
	s, err := StartSession("main", "main (sh)", "main", t.TempDir(), []string{"/bin/sh"}, 8, 60, nil)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer s.Close()

	if err := s.WriteInput([]byte("i=1; while [ $i -le 40 ]; do echo H$i; i=$((i+1)); done\n")); err != nil {
		t.Fatalf("WriteInput: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if strings.Contains(strings.Join(s.VT.Snapshot().Lines, "\n"), "H40") && s.VT.ScrollbackLen() > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for shell output and scrollback; screen=%q", strings.Join(s.VT.Snapshot().Lines, "\n"))
		}
		time.Sleep(25 * time.Millisecond)
	}

	app := &muxApp{
		rows:     9, // paneRows=8 matches the session PTY height used above
		cols:     60,
		sessions: []*Session{s},
		selected: 0,
		focus:    focusTerminal,
		backend:  NewMemoryDispatchBackend(),
		redrawCh: make(chan struct{}, 1),
	}
	app.handleInput([]byte(seqPageUp))
	if s.VT.ScrollOffset() == 0 {
		t.Fatal("PageUp through handleInput did not scroll into history")
	}
	frame := app.renderFrame()
	for _, want := range []string{"SCROLL ", "PgUp more"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("scrolled renderFrame missing %q", want)
		}
	}

	// Typing while scrolled returns to live and forwards input to the shell.
	app.handleInput([]byte("echo LIVE_AGAIN_42\n"))
	if s.VT.ScrollOffset() != 0 {
		t.Fatalf("typing should reset scroll offset, got %d", s.VT.ScrollOffset())
	}
	deadline = time.Now().Add(4 * time.Second)
	for {
		if strings.Contains(strings.Join(s.VT.Snapshot().Lines, "\n"), "LIVE_AGAIN_42") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("forwarded command did not run live; screen=%q", strings.Join(s.VT.Snapshot().Lines, "\n"))
		}
		time.Sleep(25 * time.Millisecond)
	}

	// prefix+s resets scrollback when leaving terminal focus for the sidebar.
	s.VT.ScrollBy(3)
	app.handleInput([]byte{0x02, 's'})
	if app.focus != focusSidebar || s.VT.ScrollOffset() != 0 {
		t.Fatalf("prefix+s should open sidebar and reset scrollback: focus=%v offset=%d", app.focus, s.VT.ScrollOffset())
	}
	app.handleInput([]byte{0x02, 's'})
	if app.focus != focusTerminal {
		t.Fatalf("second prefix+s should return to terminal focus, got %v", app.focus)
	}
}

func TestInspectDiffScrollKeysAndRendering(t *testing.T) {
	b := NewMemoryDispatchBackend()
	plan, err := b.SubmitPlan(DispatchPlan{
		Goal:  "Inspect a long patch",
		Tasks: []DispatchTask{{ID: "api", Title: "Long change", Brief: "edit files", Worker: "/bin/sh"}},
	})
	if err != nil {
		t.Fatalf("SubmitPlan: %v", err)
	}
	if _, err := b.ApprovePlan(plan.ID); err != nil {
		t.Fatalf("ApprovePlan: %v", err)
	}
	rec, ok := b.TaskRecord("api")
	if !ok {
		t.Fatal("missing task record after ApprovePlan")
	}

	diffStat := " file.txt | 60 ++++++++++++++++++++\n 1 file changed, 60 insertions(+)"
	var patch strings.Builder
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&patch, "+PATCH_LINE_%02d\n", i)
	}
	patchText := patch.String()
	body := inspectDiffLines(diffStat, patchText)
	if len(body) != 2+1+60 {
		t.Fatalf("inspect body line count = %d, want 63", len(body))
	}

	// Rows=15 -> paneRows=15, header=3, footer=2, bodyRows=10, maxScroll=53.
	app := &muxApp{
		backend:         b,
		inspectTaskID:   "api",
		inspectSession:  &Session{ID: "api", PlanID: plan.ID, VT: NewVT(10, 40)},
		inspectDiffStat: diffStat,
		inspectPatch:    patchText,
		inspectReady:    true,
		focus:           focusInspectTask,
		rows:            16,
		cols:            80,
	}
	bodyRows := inspectBodyRows(rec, 15)
	maxScroll := max(0, len(body)-bodyRows)
	if bodyRows != 10 || maxScroll != 53 {
		t.Fatalf("layout bodyRows=%d maxScroll=%d, want 10/53", bodyRows, maxScroll)
	}

	app.handleInspectTaskInputLocked([]byte(seqPageDown))
	if app.inspectScroll != 9 {
		t.Fatalf("PageDown scroll = %d, want 9", app.inspectScroll)
	}
	app.handleInspectTaskInputLocked([]byte(seqShiftPageDown))
	if app.inspectScroll != 18 {
		t.Fatalf("Shift+PageDown scroll = %d, want 18", app.inspectScroll)
	}
	app.handleInspectTaskInputLocked([]byte(seqEnd))
	if app.inspectScroll != maxScroll {
		t.Fatalf("End scroll = %d, want %d", app.inspectScroll, maxScroll)
	}
	app.handleInspectTaskInputLocked([]byte(seqPageUp))
	if app.inspectScroll != maxScroll-9 {
		t.Fatalf("PageUp scroll = %d, want %d", app.inspectScroll, maxScroll-9)
	}
	app.handleInspectTaskInputLocked([]byte(seqHome))
	if app.inspectScroll != 0 {
		t.Fatalf("Home scroll = %d, want 0", app.inspectScroll)
	}
	app.handleInspectTaskInputLocked([]byte("j"))
	app.handleInspectTaskInputLocked([]byte("j"))
	if app.inspectScroll != 2 {
		t.Fatalf("j j scroll = %d, want 2", app.inspectScroll)
	}
	app.handleInspectTaskInputLocked([]byte("k"))
	if app.inspectScroll != 1 {
		t.Fatalf("k scroll = %d, want 1", app.inspectScroll)
	}
	app.handleInspectTaskInputLocked([]byte("G"))
	if app.inspectScroll != maxScroll {
		t.Fatalf("G scroll = %d, want %d", app.inspectScroll, maxScroll)
	}
	app.cols = 140 // keep sidebar + full inspect footer visible in renderFrame
	app.rows = 16
	frame := app.renderFrame()
	for _, want := range []string{"lines 54-63/63", "PATCH_LINE_51", "[Esc] Back"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("renderFrame in scrolled inspect view missing %q", want)
		}
	}
	app.handleInspectTaskInputLocked([]byte("g"))
	if app.inspectScroll != 0 {
		t.Fatalf("g scroll = %d, want 0", app.inspectScroll)
	}
	// q still closes inspect and returns to sidebar.
	app.handleInspectTaskInputLocked([]byte("q"))
	if app.focus != focusSidebar {
		t.Fatalf("q in inspect should return to sidebar, got focus=%v", app.focus)
	}

	// Rendering at top shows the first page plus a line-range indicator.
	lines := renderInspectTaskLines(rec, diffStat, patchText, 0, 15, 100)
	if len(lines) != 15 {
		t.Fatalf("rendered line count = %d, want 15", len(lines))
	}
	if !strings.Contains(lines[0], "INSPECT & ACCEPT") || !strings.Contains(lines[0], "lines 1-10/63") {
		t.Fatalf("top header missing title/range: %q", lines[0])
	}
	if !strings.Contains(lines[3], "file.txt") || !strings.Contains(lines[5], "--- diff preview ---") || !strings.Contains(lines[6], "+PATCH_LINE_01") {
		t.Fatalf("top body lines unexpected: %q | %q | %q", lines[3], lines[5], lines[6])
	}
	if !strings.Contains(lines[14], "Accept & Advance") || !strings.Contains(lines[14], "[Esc] Back") {
		t.Fatalf("footer keys missing: %q", lines[14])
	}

	// Rendering scrolled to the bottom shows the tail of the patch and clamps oversized offsets.
	bottom := renderInspectTaskLines(rec, diffStat, patchText, 999, 15, 100)
	if !strings.Contains(bottom[0], "lines 54-63/63") {
		t.Fatalf("bottom header range unexpected: %q", bottom[0])
	}
	if !strings.Contains(bottom[3], "+PATCH_LINE_51") || !strings.Contains(bottom[12], "+PATCH_LINE_60") {
		t.Fatalf("bottom body lines unexpected: %q ... %q", bottom[3], bottom[12])
	}
	if !strings.Contains(bottom[14], "[Esc] Back") {
		t.Fatalf("bottom footer keys missing: %q", bottom[14])
	}

	// Negative offsets clamp to the first page; short bodies without overflow stay fixed.
	top := renderInspectTaskLines(rec, diffStat, patchText, -5, 15, 100)
	if !strings.Contains(top[3], "file.txt") || !strings.Contains(top[6], "+PATCH_LINE_01") {
		t.Fatalf("negative scroll should clamp to top: %q %q", top[3], top[6])
	}
	short := renderInspectTaskLines(rec, " file.txt | 1 +", "+only\n", 5, 15, 100)
	if strings.Contains(short[0], "lines ") {
		t.Fatalf("non-overflowing graph should not show range indicator: %q", short[0])
	}
	if !strings.Contains(strings.Join(short, ""), "+only") {
		t.Fatal("short diff preview missing")
	}
}
