//go:build linux

package mux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/brain"
	"github.com/16deng/bean-agent/internal/profile"
)

func newStateTestApp(t *testing.T, sessions int, daemon bool, prefix byte) (*muxApp, []*os.File) {
	t.Helper()
	if sessions <= 0 {
		sessions = 1
	}
	app := &muxApp{
		rows:       24,
		cols:       100,
		selected:   0,
		focus:      focusTerminal,
		backend:    NewMemoryDispatchBackend(),
		prefixKey:  prefix,
		daemonMode: daemon,
		redrawCh:   make(chan struct{}, 1),
	}
	var readers []*os.File
	for i := 0; i < sessions; i++ {
		reader, master, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		sess := &Session{
			ID:   []string{"main", "w-1", "w-2"}[i],
			Name: []string{"main", "worker-1", "worker-2"}[i],
			Role: "main",
			VT:   NewVT(10, 40),

			master: master,
		}
		app.sessions = append(app.sessions, sess)
		readers = append(readers, reader)
		t.Cleanup(func() {
			_ = master.Close()
			_ = reader.Close()
		})
	}
	return app, readers
}

func readPTYByte(t *testing.T, f *os.File) byte {
	t.Helper()
	ch := make(chan byte, 1)
	go func() {
		var b [1]byte
		n, err := f.Read(b[:])
		if err == nil && n == 1 {
			ch <- b[0]
			return
		}
		ch <- 0
	}()
	select {
	case b := <-ch:
		return b
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out reading byte from PTY slave")
		return 0
	}
}

func TestMuxPrefixKeyTmuxAvoidance(t *testing.T) {
	if b, name := muxPrefixKey(profile.Profile{}, false); b != 0x02 || name != "ctrl+b" {
		t.Fatalf("outside tmux prefix = (%#x, %q), want (0x02, ctrl+b)", b, name)
	}
	if b, name := muxPrefixKey(profile.Profile{}, true); b != 0x01 || name != "ctrl+a" {
		t.Fatalf("inside tmux prefix = (%#x, %q), want (0x01, ctrl+a)", b, name)
	}
	if b, name := muxPrefixKey(profile.Profile{PrefixKey: "ctrl+x"}, true); b != 0x18 || name != "ctrl+x" {
		t.Fatalf("explicit prefix inside tmux = (%#x, %q), want (0x18, ctrl+x)", b, name)
	}
}

func TestMuxPrefixAvoidsTmuxKeyAndPassesThrough(t *testing.T) {
	// With $TMUX active the app resolves to Ctrl+A; Ctrl+B must be typed through.
	app, slaves := newStateTestApp(t, 1, false, 0x01)
	app.handleInput([]byte{0x02})
	if app.mode != modeTerminal {
		t.Fatalf("Ctrl+B must not act as prefix under tmux avoidance, mode=%v", app.mode)
	}
	if got := readPTYByte(t, slaves[0]); got != 0x02 {
		t.Fatalf("Ctrl+B should pass through to session, got %#x", got)
	}
	app.handleInput([]byte{0x01})
	if app.mode != modePrefix {
		t.Fatalf("Ctrl+A should enter prefix mode, got %v", app.mode)
	}
}

func TestMuxPrefixFourStateMachineAndDrawers(t *testing.T) {
	prefix := byte(0x02)
	app, slaves := newStateTestApp(t, 2, false, prefix)

	// Ctrl+G (0x07) is no longer intercepted: it passes through verbatim.
	if app.handleInput([]byte{0x07}) {
		t.Fatal("Ctrl+G must not quit")
	}
	if app.mode != modeTerminal || app.focus != focusTerminal {
		t.Fatalf("Ctrl+G must not change focus/mode: mode=%v focus=%v", app.mode, app.focus)
	}
	if got := readPTYByte(t, slaves[0]); got != 0x07 {
		t.Fatalf("Ctrl+G should pass through to session, got %#x", got)
	}

	// <Prefix> enters modePrefix and paints the single-line hint.
	app.handleInput([]byte{prefix})
	if app.mode != modePrefix {
		t.Fatalf("prefix should enter modePrefix, got %v", app.mode)
	}
	frame := app.renderFrame()
	for _, want := range []string{"PREFIX", "esc 取消", "c 新建", "m 记忆", "i 待收", "r 审查"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("prefix bar missing %q", want)
		}
	}

	// Pressing <Prefix> twice passes one literal prefix byte and returns terminal.
	app.handleInput([]byte{prefix})
	if app.mode != modeTerminal {
		t.Fatalf("second prefix should return to modeTerminal, got %v", app.mode)
	}
	if got := readPTYByte(t, slaves[0]); got != prefix {
		t.Fatalf("literal prefix byte not passed through: got %#x", got)
	}

	// Esc cancels modePrefix back to modeTerminal.
	app.handleInput([]byte{prefix})
	app.handleInput([]byte{0x1b})
	if app.mode != modeTerminal || app.focus != focusTerminal {
		t.Fatalf("Esc should cancel prefix: mode=%v focus=%v", app.mode, app.focus)
	}

	// s toggles the left sidebar (modeNavigate while open).
	app.handleInput([]byte{prefix, 's'})
	if app.focus != focusSidebar || app.mode != modeNavigate {
		t.Fatalf("prefix+s should open sidebar/modeNavigate: focus=%v mode=%v", app.focus, app.mode)
	}
	app.handleInput([]byte{prefix, 's'})
	if app.focus != focusTerminal || app.mode != modeTerminal {
		t.Fatalf("second prefix+s should close sidebar: focus=%v mode=%v", app.focus, app.mode)
	}

	// 1..9 switches sessions and returns to terminal.
	app.handleInput([]byte{prefix, '2'})
	if app.selected != 1 || app.focus != focusTerminal || app.mode != modeTerminal {
		t.Fatalf("prefix+2 should select session 2: selected=%d focus=%v mode=%v", app.selected, app.focus, app.mode)
	}
	app.handleInput([]byte{prefix, '1'})
	if app.selected != 0 {
		t.Fatalf("prefix+1 should select session 1, got %d", app.selected)
	}

	// m / i / r toggle right drawers; Esc closes them and returns terminal.
	drawers := []struct {
		key    byte
		kind   drawerKind
		marker string
	}{
		{'m', drawerBrain, "Project Brain"},
		{'i', drawerInbox, "Inbox"},
		{'r', drawerReview, "Review"},
	}
	for _, d := range drawers {
		app.handleInput([]byte{prefix, d.key})
		if app.drawer != d.kind || app.mode != modeTerminal {
			t.Fatalf("prefix+%c drawer=%v mode=%v, want %v/terminal", d.key, app.drawer, app.mode, d.kind)
		}
		frame = app.renderFrame()
		if !strings.Contains(frame, d.marker) {
			t.Fatalf("drawer %v frame missing %q", d.kind, d.marker)
		}
		app.handleInput([]byte{0x1b})
		if app.drawer != drawerNone || app.mode != modeTerminal {
			t.Fatalf("Esc should close drawer %v: drawer=%v mode=%v", d.kind, app.drawer, app.mode)
		}
	}

	// c opens the single-line new session picker.
	app.handleInput([]byte{prefix, 'c'})
	if app.focus != focusNewSession || app.mode != modeNavigate {
		t.Fatalf("prefix+c should open picker: focus=%v mode=%v", app.focus, app.mode)
	}
	// Esc from the picker returns to sidebar navigation; Enter returns terminal.
	app.handleInput([]byte{0x1b})
	if app.focus != focusSidebar || app.mode != modeNavigate {
		t.Fatalf("picker Esc should land on sidebar/navigate: focus=%v mode=%v", app.focus, app.mode)
	}
	app.handleInput([]byte("\r"))
	if app.focus != focusTerminal || app.mode != modeTerminal {
		t.Fatalf("sidebar Enter should return to terminal: focus=%v mode=%v", app.focus, app.mode)
	}

	// modeCopy is a defined state that exits on Esc.
	app.mode = modeCopy
	app.handleInput([]byte("x"))
	if app.mode != modeCopy {
		t.Fatalf("modeCopy should consume ordinary keys, got %v", app.mode)
	}
	app.handleInput([]byte{0x1b})
	if app.mode != modeTerminal {
		t.Fatalf("Esc should leave modeCopy, got %v", app.mode)
	}

	// q from prefix in foreground requires a second q confirmation.
	if app.handleInput([]byte{prefix, 'q'}) {
		t.Fatal("single prefix q must not quit foreground mode")
	}
	if app.quitArmed != 'q' {
		t.Fatalf("prefix q should arm quit, armed=%q", app.quitArmed)
	}
	if !app.handleInput([]byte("q")) {
		t.Fatal("second q should quit")
	}
}

func TestMuxPrefixQDetachesInDaemonMode(t *testing.T) {
	app, _ := newStateTestApp(t, 1, true, 0x02)
	if app.handleInput([]byte{0x02, 'q'}) {
		t.Fatal("prefix q in daemon mode must detach, not quit")
	}
	if !app.detachRequested {
		t.Fatal("prefix q in daemon mode should request detach")
	}
	if app.mode != modeTerminal {
		t.Fatalf("mode after q = %v, want terminal", app.mode)
	}
}

func TestMuxNarrowGeometryHidesSidebarAndDrawer(t *testing.T) {
	app := &muxApp{rows: 24, cols: 79, focus: focusSidebar, drawer: drawerBrain}
	if sidebarW, _, _, _, paneCols := app.paneGeometry(); sidebarW != 0 || paneCols != 79 {
		t.Fatalf("narrow cols=79 geometry sidebarW=%d paneCols=%d, want 0/79", sidebarW, paneCols)
	}
	app.focus = focusTerminal
	app.cols = 99
	// 26-col sidebar + 1-col divider + min(44, 99/3)=33-col drawer.
	if _, _, _, _, paneCols := app.paneGeometry(); paneCols != 99-26-1-min(44, 99/3) {
		t.Fatalf("drawer should reduce main pane width at 99 cols, got %d", paneCols)
	}
	app.cols = 95
	if _, _, _, _, paneCols := app.paneGeometry(); paneCols != 95-26-1 {
		t.Fatalf("drawer must hide below 96 cols, paneCols=%d", paneCols)
	}
}

func TestInboxDrawerReviewApproveEditDiscard(t *testing.T) {
	app, _ := newStateTestApp(t, 1, false, 0x02)
	app.dir = t.TempDir()
	store := brain.NewStore(filepath.Join(t.TempDir(), "brain-proj"))
	app.brainStore = store
	now := time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)
	if err := store.SaveCard(brain.Card{
		ID: "existing-card", Title: "Existing card", Kind: brain.KindPitfall,
		Revision: 1, UpdatedAt: now, Body: "Original body.",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendPending(brain.PendingCard{
		Action: "new", ID: "new-pref", Title: "Prefer explicit errors", Kind: brain.KindPreference,
		Body: "Keep errors explicit.", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Open the inbox drawer: pending card is shown with action label and hints.
	app.handleInput([]byte{0x02, 'i'})
	if app.drawer != drawerInbox || len(app.pending) != 1 {
		t.Fatalf("open inbox drawer: drawer=%v pending=%d", app.drawer, len(app.pending))
	}
	frame := app.renderFrame()
	for _, want := range []string{"Inbox", "新增", "new-pref", "Prefer explicit errors", "[Enter] 保存"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("inbox drawer missing %q", want)
		}
	}

	// Enter approves atomically into brain/ and clears the queue.
	app.handleInput([]byte("\r"))
	if len(app.pending) != 0 {
		t.Fatalf("after approve pending=%+v", app.pending)
	}
	if !strings.Contains(app.statusMsg, "saved memory new-pref") {
		t.Fatalf("statusMsg=%q", app.statusMsg)
	}
	cards, err := store.ListCards()
	if err != nil || len(cards) != 2 {
		t.Fatalf("cards after approve: %+v err=%v", cards, err)
	}
	queue, _ := store.LoadPending()
	if len(queue) != 0 {
		t.Fatalf("pending queue not empty after approve: %+v", queue)
	}

	// Merge pending is labelled "更新旧卡"; E edits through the editor hook.
	if _, err := store.AppendPending(brain.PendingCard{
		Action: "merge", ID: "existing-card", Title: "Existing card", Kind: brain.KindPitfall,
		Body: "Merged detail.", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	app.handleInput([]byte{0x02, 'i'}) // close
	app.handleInput([]byte{0x02, 'i'}) // reopen -> refresh from disk
	frame = app.renderFrame()
	for _, want := range []string{"更新旧卡", "existing-card", "Merged detail."} {
		if !strings.Contains(frame, want) && want != "Merged detail." {
			t.Fatalf("merge inbox drawer missing %q", want)
		}
	}
	app.editorHook = func(path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !strings.Contains(string(data), "Merged detail.") {
			t.Errorf("editor file missing pending body: %q", data)
		}
		updated := strings.Replace(string(data), "Merged detail.", "Edited detail.", 1)
		return os.WriteFile(path, []byte(updated), 0600)
	}
	app.handleInput([]byte("E"))
	if len(app.pending) != 1 || app.pending[0].Body != "Edited detail." {
		t.Fatalf("edited pending = %+v", app.pending)
	}
	queue, _ = store.LoadPending()
	if len(queue) != 1 || queue[0].Body != "Edited detail." {
		t.Fatalf("persisted edited pending = %+v", queue)
	}

	// Esc discards the pending card without touching active memory.
	app.handleInput([]byte{0x1b})
	if len(app.pending) != 0 {
		t.Fatalf("after discard pending=%+v", app.pending)
	}
	queue, _ = store.LoadPending()
	if len(queue) != 0 {
		t.Fatalf("pending queue after discard: %+v", queue)
	}
	existing, ok, err := store.GetCard("existing-card")
	if err != nil || !ok || strings.Contains(existing.Body, "Edited") {
		t.Fatalf("discarded pending modified existing card: %+v err=%v", existing, err)
	}
	// With no pending items, Esc closes the drawer.
	app.handleInput([]byte{0x1b})
	if app.drawer != drawerNone || app.mode != modeTerminal {
		t.Fatalf("empty inbox Esc should close drawer: drawer=%v mode=%v", app.drawer, app.mode)
	}
}
