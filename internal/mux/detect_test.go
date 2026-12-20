package mux

import (
	"testing"
	"time"
)

func TestDetectFromLinesStates(t *testing.T) {
	if st, src, _ := DetectFromLines([]string{"● Read(internal/mux/detect.go)", "esc to interrupt"}); st != StateWorking || src != SignalPTY {
		t.Fatalf("working marker -> (%v,%v), want (working,pty)", st, src)
	}
	if st, src, _ := DetectFromLines([]string{"Do you want to proceed?", "❯ 1. Yes  2. No", "Esc to cancel"}); st != StateBlocked || src != SignalPTY {
		t.Fatalf("blocked marker -> (%v,%v), want (blocked,pty)", st, src)
	}
	if st, src, _ := DetectFromLines([]string{"some earlier line", "❯ "}); st != StateIdle || src != SignalPTY {
		t.Fatalf("idle prompt -> (%v,%v), want (idle,pty)", st, src)
	}
	// Unknown text must never be guessed as blocked.
	if st, src, _ := DetectFromLines([]string{"totally new CLI v999 output", "no known marker here"}); st != StateUnknown || src != SignalNone {
		t.Fatalf("unknown text -> (%v,%v), want (unknown,none)", st, src)
	}
}

func TestDetectUnknownWhenContentChangesWithoutKnownFeatures(t *testing.T) {
	now := time.Unix(1000, 0)
	det := NewStateDetectorWithClock(func() time.Time { return now })
	for i := 0; i < 5; i++ {
		res := det.Observe(DetectInput{
			Seq:    uint64(i + 1),
			Bottom: []string{"new upstream CLI output line " + string(rune('a'+i))},
		})
		if res.State != StateUnknown || res.Source != SignalNone {
			t.Fatalf("sample %d: got (%v,%v), want (unknown,none)", i, res.State, res.Source)
		}
		now = now.Add(DetectDebounceInterval)
	}
}

func TestDetectBlockedImmediateAndHookPriority(t *testing.T) {
	now := time.Unix(2000, 0)
	det := NewStateDetectorWithClock(func() time.Time { return now })
	res := det.Observe(DetectInput{Seq: 1, Bottom: []string{"working", "esc to interrupt"}})
	if res.State != StateWorking || res.Source != SignalPTY {
		t.Fatalf("working: %+v", res)
	}
	// Blocked is reported immediately without any debounce samples.
	res = det.Observe(DetectInput{Seq: 2, Bottom: []string{"Approve command?", "[1] Allow once"}})
	if res.State != StateBlocked || res.Source != SignalPTY {
		t.Fatalf("blocked must be immediate: %+v", res)
	}
	// Hook signal is first-class and overrides PTY markers.
	res = det.Observe(DetectInput{Seq: 3, OSCState: "blocked", OSCSummary: "needs approval", Bottom: []string{"esc to interrupt"}})
	if res.State != StateBlocked || res.Source != SignalHook || res.Summary != "needs approval" {
		t.Fatalf("hook blocked: %+v", res)
	}
	res = det.Observe(DetectInput{Seq: 4, OSCState: "working", OSCSummary: "running tests", Bottom: []string{"❯ "}})
	if res.State != StateWorking || res.Source != SignalHook {
		t.Fatalf("hook working: %+v", res)
	}
}

func TestDetectDebounceWorkingToIdleThreeSamples(t *testing.T) {
	now := time.Unix(3000, 0)
	det := NewStateDetectorWithClock(func() time.Time { return now })
	working := DetectInput{Seq: 1, Bottom: []string{"✻ Thinking", "esc to interrupt"}}
	if res := det.Observe(working); res.State != StateWorking {
		t.Fatalf("initial working: %+v", res)
	}
	idleLines := []string{"│ > "}
	seq := uint64(2)
	// Sample 1 at +100ms: still working.
	now = now.Add(DetectDebounceInterval)
	if res := det.Observe(DetectInput{Seq: seq, Bottom: idleLines}); res.State != StateWorking {
		t.Fatalf("after 1 idle sample got %v, want working", res.State)
	}
	// Sample 2 at +200ms: still working.
	now = now.Add(DetectDebounceInterval)
	seq++
	if res := det.Observe(DetectInput{Seq: seq, Bottom: idleLines}); res.State != StateWorking {
		t.Fatalf("after 2 idle samples got %v, want working", res.State)
	}
	// Sample 3 at +300ms: settles to idle.
	now = now.Add(DetectDebounceInterval)
	seq++
	res := det.Observe(DetectInput{Seq: seq, Bottom: idleLines})
	if res.State != StateIdle || res.Source != SignalPTY {
		t.Fatalf("after 3 idle samples got %+v, want idle/pty", res)
	}
}

func TestDetectDebounceResetsOnActivityAndCapsAt700ms(t *testing.T) {
	now := time.Unix(4000, 0)
	det := NewStateDetectorWithClock(func() time.Time { return now })
	det.Observe(DetectInput{Seq: 1, Bottom: []string{"esc to interrupt"}})
	idleSeq := uint64(2)
	now = now.Add(DetectDebounceInterval)
	det.Observe(DetectInput{Seq: idleSeq, Bottom: []string{"❯ "}})
	now = now.Add(DetectDebounceInterval)
	det.Observe(DetectInput{Seq: idleSeq + 1, Bottom: []string{"❯ "}})
	// Activity resets the idle streak.
	now = now.Add(DetectDebounceInterval)
	if res := det.Observe(DetectInput{Seq: idleSeq + 2, Bottom: []string{"esc to interrupt"}}); res.State != StateWorking {
		t.Fatalf("activity should keep working: %+v", res)
	}
	// Start a new idle streak; after the 700ms cap it must settle even with
	// fewer than 3 samples.
	now = now.Add(DetectDebounceInterval)
	det.Observe(DetectInput{Seq: 10, Bottom: []string{"❯ "}})
	now = now.Add(DetectDebounceMax)
	res := det.Observe(DetectInput{Seq: 10, Bottom: []string{"❯ "}})
	if res.State != StateIdle {
		t.Fatalf("debounce must cap at 700ms, got %+v", res)
	}
}

func TestDetectSkipsUnchangedFrameRescan(t *testing.T) {
	now := time.Unix(5000, 0)
	det := NewStateDetectorWithClock(func() time.Time { return now })
	// Same Seq must reuse the cached classification even if lines differ.
	det.Observe(DetectInput{Seq: 7, Bottom: []string{"esc to interrupt"}})
	res := det.Observe(DetectInput{Seq: 7, Bottom: []string{"Approve command?"}})
	if res.State != StateWorking {
		t.Fatalf("unchanged Seq should reuse cached working, got %+v", res)
	}
	// A new Seq re-scans and immediately reports blocked.
	res = det.Observe(DetectInput{Seq: 8, Bottom: []string{"Approve command?"}})
	if res.State != StateBlocked {
		t.Fatalf("changed Seq should detect blocked, got %+v", res)
	}
}

func TestDisplayStateDerivesDoneForUnfocusedUnread(t *testing.T) {
	if got := DisplayState(StateIdle, false, true); got != StateDone {
		t.Fatalf("unfocused idle unread = %v, want done", got)
	}
	if got := DisplayState(StateIdle, true, true); got != StateIdle {
		t.Fatalf("focused session = %v, want idle", got)
	}
	if got := DisplayState(StateIdle, false, false); got != StateIdle {
		t.Fatalf("focused/read idle = %v, want idle", got)
	}
	if got := DisplayState(StateWorking, false, true); got != StateWorking {
		t.Fatalf("working stays working, got %v", got)
	}
	if got := DisplayState(StateUnknown, false, true); got != StateUnknown {
		t.Fatalf("unknown stays unknown, got %v", got)
	}
}

func TestVTContentSeqAndBottomLines(t *testing.T) {
	vt := NewVT(6, 30)
	seq0 := vt.ContentSeq()
	if seq0 != 0 {
		t.Fatalf("initial ContentSeq = %d", seq0)
	}
	vt.Write([]byte("alpha\r\n\x1b[31mbeta\x1b[0m\r\n"))
	seq1 := vt.ContentSeq()
	if seq1 <= seq0 {
		t.Fatalf("ContentSeq did not advance: %d -> %d", seq0, seq1)
	}
	// Cursor-only movement must not count as content change.
	vt.Write([]byte("\x1b[1;1H"))
	if seq2 := vt.ContentSeq(); seq2 != seq1 {
		t.Fatalf("cursor move changed ContentSeq: %d -> %d", seq1, seq2)
	}
	lines := vt.BottomLines(2)
	if len(lines) != 2 {
		t.Fatalf("BottomLines(2) = %#v", lines)
	}
	if lines[0] != "beta" || lines[1] != "alpha" {
		t.Fatalf("BottomLines order/strip wrong: %#v", lines)
	}
	vt.Write([]byte("\x1b[2J\x1b[H"))
	if vt.ContentSeq() <= seq1 {
		t.Fatalf("erase must advance ContentSeq")
	}
	if got := vt.BottomLines(3); len(got) != 0 {
		t.Fatalf("blank screen BottomLines = %#v", got)
	}
}
