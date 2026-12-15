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

func TestDeskRollupCountsAndWidth(t *testing.T) {
	store := Store{Dir: t.TempDir()}
	idle := State{Version: 1, Repository: "/tmp/demo", Config: Config{Main: "codex"}}
	pending, _ := store.inboxEntries(idle)
	rollup := computeDeskRollup(idle, pending)
	if rollup != (deskRollup{}) {
		t.Fatalf("expected zero rollup for idle state, got %+v", rollup)
	}
	a := deskAppearance{color: true, pending: len(pending), rollup: rollup}
	if line := a.rollupLine(80); !strings.Contains(line, "idle") {
		t.Fatalf("expected idle rollup, got %q", line)
	}

	plan := Plan{
		Proposal: Proposal{
			Goal: "Multi-ticket rollup",
			Tickets: []Ticket{
				{ID: "t1", Title: "Fix", Brief: "Fix", Agent: "builder", Write: []string{"a.go"}},
				{ID: "t2", Title: "Test", Brief: "Test", Agent: "builder", Write: []string{"b.go"}},
				{ID: "t3", Title: "Docs", Brief: "Docs", Agent: "builder", Write: []string{"c.go"}},
			},
		},
		Base: strings.Repeat("a", 40),
	}
	st := State{
		Version:    1,
		Repository: "/tmp/demo",
		Config:     Config{Main: "codex"},
		Issues: []Issue{
			{
				Number:   1,
				Phase:    "awaiting_acceptance",
				Approved: true,
				Final:    strings.Repeat("b", 64),
				Plan:     Plan{Proposal: Proposal{Goal: "Older delivery"}, Base: strings.Repeat("a", 40)},
			},
			{
				Number:   2,
				Phase:    "working",
				Approved: true,
				Plan:     plan,
				Runs: map[string]Run{
					"t1": {Status: "needs_check", Reason: "worker lost", Attempts: []Attempt{{Number: 1}}},
					"t2": {Status: "running"},
					"t3": {Status: "ready"},
				},
			},
		},
	}
	pending, history := store.inboxEntries(st)
	r := computeDeskRollup(st, pending)
	if r.needsYou != 2 || !r.urgent || r.working != 1 || r.ready != 1 {
		t.Fatalf("unexpected rollup counts: %+v", r)
	}
	a = deskAppearance{color: true, pending: len(pending), rollup: r}
	wide := a.rollupLine(80)
	for _, want := range []string{"2 needs you", "1 working", "1 ready"} {
		if !strings.Contains(wide, want) {
			t.Fatalf("80-col rollup missing %q: %q", want, wide)
		}
	}
	if _, used := fitDeskLine(wide, 79); used > 79 {
		t.Fatalf("80-col rollup overflowed: %d", used)
	}
	narrow := a.rollupLine(40)
	if _, used := fitDeskLine(narrow, 39); used > 39 {
		t.Fatalf("40-col rollup overflowed: %d", used)
	}
	// Verify every rendered line fits within 80x24 and 40x20 across desk & composer views.
	for _, size := range [][2]int{{80, 24}, {40, 20}} {
		w, h := size[0], size[1]
		screens := []string{
			a.renderDesk(st, &st.Issues[1], append(pending, history...), w, h, inboxPage, 0, 0, deskDetail{}, "", nil),
			renderDiscussionComposer(discussionDraft{Text: "hello", Cursor: 5}, "codex", nil, w, h, "", nil, a.rollupLine(w)),
			(&discussionComposer{issue: 2, draft: discussionDraft{Text: "note", Cursor: 4}}).renderIssue(&st.Issues[1], w, h, "", a.rollupLine(w)),
		}
		for idx, scr := range screens {
			body, _ := splitDeskCursor(scr)
			lines := strings.Split(body, "\n")
			if len(lines) > h {
				t.Fatalf("screen %d (%dx%d) exceeded height: %d lines", idx, w, h, len(lines))
			}
			for ln, line := range lines {
				fit, used := fitDeskLine(line, w-1)
				if used > w-1 || fit != line {
					t.Fatalf("screen %d (%dx%d) line %d overflowed width %d: %q", idx, w, h, ln, w-1, line)
				}
			}
		}
	}
}

func TestSelectNextAttentionPriorityOrder(t *testing.T) {
	if _, _, ok := selectNextAttention(nil); ok {
		t.Fatal("expected no attention item for empty pending list")
	}
	acceptIssue := Issue{Number: 1, Phase: "awaiting_acceptance", Final: strings.Repeat("1", 64)}
	planIssue := Issue{Number: 2, Phase: "draft"}
	items := []row{
		{label: "Accept delivery  #1", status: "awaiting_acceptance", acceptDelivery: &acceptIssue},
		{label: "Review plan  #2", status: "awaiting_approval", reviewPlan: &planIssue},
		{label: "Check attempt  #2  t1 / 1", status: "needs_check"},
	}
	got, idx, ok := selectNextAttention(items)
	if !ok || idx != 2 || got.status != "needs_check" {
		t.Fatalf("expected needs_check first, got idx=%d item=%+v ok=%v", idx, got, ok)
	}
	got, idx, ok = selectNextAttention(items[:2])
	if !ok || idx != 1 || got.reviewPlan == nil {
		t.Fatalf("expected Review plan over Accept delivery, got idx=%d item=%+v ok=%v", idx, got, ok)
	}
	got, idx, ok = selectNextAttention(items[:1])
	if !ok || idx != 0 || got.acceptDelivery == nil {
		t.Fatalf("expected Accept delivery when only item, got idx=%d item=%+v ok=%v", idx, got, ok)
	}
}

func openTestPTY(t *testing.T, cols, rows uint16) (master, slave *os.File) {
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

type ptyCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *ptyCapture) start(r *os.File) {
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

func (c *ptyCapture) waitFor(t *testing.T, substr string, timeout time.Duration) string {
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
	t.Fatalf("timed out waiting for %q in PTY output (last 400 bytes: %q)", substr, s[max(0, len(s)-400):])
	return ""
}

func (c *ptyCapture) reset() {
	c.mu.Lock()
	c.buf.Reset()
	c.mu.Unlock()
}

func TestDeskCtrlNJumpPreservesDraftAndProtectsConfirmationPTY(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	dir := t.TempDir()
	store := Store{Dir: dir}

	plan := Plan{
		Proposal: Proposal{
			Goal: "Approve target plan",
			Tickets: []Ticket{
				{ID: "t1", Title: "Add rollup", Brief: "Implement rollup", Agent: "builder", Write: []string{"desk.go"}},
			},
		},
		Base: strings.Repeat("a", 40),
	}
	// Case 1: Empty inbox -> Ctrl+N shows "Nothing needs attention" without leaving composer.
	idleState := State{Version: 1, Repository: dir, Config: Config{Main: "codex"}}
	if err := atomicJSON(dir, store.statePath(), idleState); err != nil {
		t.Fatal(err)
	}
	master, slave := openTestPTY(t, 80, 24)
	cap := &ptyCapture{}
	cap.start(master)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- store.desk(ctx, slave, slave) }()

	cap.waitFor(t, "○ idle", 3*time.Second)
	_, _ = master.Write([]byte("half draft"))
	cap.waitFor(t, "half draft", 3*time.Second)
	_, _ = master.Write([]byte{0x0e}) // Ctrl+N
	cap.waitFor(t, nothingNeedsAttentionNotice, 3*time.Second)

	// Case 2: Write a state with both Review plan and Accept delivery; Ctrl+N picks Review plan,
	// checkpoints draft on disk, and 'q' returns with draft intact.
	planState := State{
		Version:    1,
		Repository: dir,
		Config:     Config{Main: "codex"},
		Issues: []Issue{
			{
				Number:   1,
				Phase:    "awaiting_acceptance",
				Approved: true,
				Final:    strings.Repeat("b", 64),
				Plan:     Plan{Proposal: Proposal{Goal: "Older delivery"}, Base: strings.Repeat("a", 40)},
			},
			{
				Number: 2,
				Phase:  "draft",
				Digest: digest(plan),
				Plan:   plan,
			},
		},
	}
	if err := atomicJSON(dir, store.statePath(), planState); err != nil {
		t.Fatal(err)
	}
	cap.reset()
	_, _ = master.Write([]byte{0x0e}) // Ctrl+N
	cap.waitFor(t, "Plan #2 awaiting approval", 3*time.Second)

	// Draft must have been checkpointed to disk before jumping.
	var saved discussionDraft
	if err := readJSON(filepath.Join(dir, "discussion-draft.json"), &saved); err != nil {
		t.Fatalf("expected draft checkpoint on disk: %v", err)
	}
	if saved.Text != "half draft" {
		t.Fatalf("expected checkpointed draft %q, got %q", "half draft", saved.Text)
	}

	// Case 3: Enter Approve confirmation screen ('a'), press Ctrl+N -> must NOT bypass or interrupt confirmation.
	cap.reset()
	_, _ = master.Write([]byte{'a'})
	cap.waitFor(t, "Approve plan #2?", 3*time.Second)
	_, _ = master.Write([]byte{0x0e}) // Ctrl+N while in confirmation modal
	time.Sleep(100 * time.Millisecond)
	cap.reset()
	_, _ = master.Write([]byte{'n'}) // Cancel confirmation -> back to plan detail
	cap.waitFor(t, "Plan #2 awaiting approval", 3*time.Second)

	// Case 4: Press 'q' from plan detail -> returns to main discussion composer with draft intact.
	cap.reset()
	_, _ = master.Write([]byte{'q'})
	cap.waitFor(t, "half draft", 3*time.Second)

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
