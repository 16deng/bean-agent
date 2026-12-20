package mux

import (
	"strings"
	"time"
)

// AgentState is the layered, honest status used by the mux UI.
type AgentState string

const (
	StateWorking AgentState = "working"
	StateBlocked AgentState = "blocked"
	StateIdle    AgentState = "idle"
	StateDone    AgentState = "done"    // view-layer derived: non-focused working -> idle and unread
	StateUnknown AgentState = "unknown" // unknown CLI version or no known feature matched
)

// SignalSource records which layer produced the state.
type SignalSource string

const (
	SignalHook SignalSource = "hook" // first-class signal (Claude Code hooks / OSC 7501)
	SignalPTY  SignalSource = "pty"  // second-class fallback (bottom semantic line matching)
	SignalNone SignalSource = "none" // no match -> StateUnknown
)

const (
	// DetectDebounceSamples is the number of consecutive idle samples required
	// before a working session settles back to idle.
	DetectDebounceSamples = 3
	// DetectDebounceInterval is the nominal sampling interval for the debounce.
	DetectDebounceInterval = 100 * time.Millisecond
	// DetectDebounceMax caps how long a working -> idle transition may wait.
	DetectDebounceMax = 700 * time.Millisecond
)

// DetectInput is one sampled frame of a session's terminal state.
type DetectInput struct {
	Seq        uint64
	OSCState   string
	OSCSummary string
	Title      string
	Bottom     []string
}

// DetectResult is the state produced for one sample.
type DetectResult struct {
	State   AgentState
	Source  SignalSource
	Summary string
}

var (
	blockedMarkers = []string{
		"do you want to proceed",
		"do you want to allow",
		"do you want to make this edit",
		"allow once",
		"allow this tool",
		"allow for this session",
		"approve command?",
		"waiting for your approval",
		"waiting for approval",
		"yes, and don't ask again",
		"[1] allow once",
		"esc to cancel",
		"enter to confirm · esc to cancel",
	}
	workingMarkers = []string{
		"esc to interrupt",
		"ctrl+c to interrupt",
		"ctrl-c to interrupt",
		"esc to stop",
		"thinking…",
		"thinking...",
		"working…",
		"working...",
		"running…",
		"running...",
	}
	idlePromptMarkers = []string{
		"❯",
		"›",
		"claude>",
		"codex>",
		"? for shortcuts",
	}
	idlePromptPrefixes = []string{
		">",
		"$ ",
	}
)

// DetectFromLines classifies the recent bottom lines of a PTY screen using
// known Claude Code / Codex / generic shell semantic markers. It never guesses
// blocked when nothing matches: no match yields (StateUnknown, SignalNone).
func DetectFromLines(lines []string) (AgentState, SignalSource, string) {
	var matched string
	for _, line := range lines {
		lower := strings.ToLower(line)
		for _, marker := range blockedMarkers {
			if strings.Contains(lower, marker) {
				return StateBlocked, SignalPTY, line
			}
		}
	}
	for _, line := range lines {
		lower := strings.ToLower(line)
		for _, marker := range workingMarkers {
			if strings.Contains(lower, marker) {
				return StateWorking, SignalPTY, line
			}
		}
		if matched == "" && isSpinnerLine(line) {
			matched = line
		}
	}
	if matched != "" {
		return StateWorking, SignalPTY, matched
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		for _, marker := range idlePromptMarkers {
			if strings.Contains(lower, marker) {
				return StateIdle, SignalPTY, trimmed
			}
		}
		candidate := strings.TrimLeft(trimmed, "│┃|▌ ")
		for _, prefix := range idlePromptPrefixes {
			if strings.HasPrefix(candidate, prefix) {
				return StateIdle, SignalPTY, trimmed
			}
		}
	}
	return StateUnknown, SignalNone, ""
}

func isSpinnerLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	r := []rune(trimmed)[0]
	switch r {
	case '✶', '✻', '✢', '✳', '✺', '✹', '✸', '✷', '∙', '●', '◐', '◓', '◑', '◒', '⠋', '⠙', '⠹', '⠸', '⠼', '⠴', '⠦', '⠧', '⠇', '⠏':
		return true
	}
	return false
}

// hookState maps a first-class hook state (OSC 7501 / Claude Code hooks) to an
// AgentState. Only known states are accepted.
func hookState(oscState, summary string) (AgentState, bool) {
	switch normalizeOSCState(oscState) {
	case "working":
		return StateWorking, true
	case "blocked":
		return StateBlocked, true
	case "idle":
		return StateIdle, true
	case "done":
		return StateDone, true
	}
	return StateUnknown, false
}

// StateDetector debounces layered state signals for a single session.
type StateDetector struct {
	now func() time.Time

	haveSeq   bool
	lastSeq   uint64
	lastOSC   string
	cachedRaw AgentState
	cachedSrc SignalSource
	cachedSum string

	state     AgentState
	source    SignalSource
	summary   string
	idleCount int
	idleSince time.Time
}

// NewStateDetector returns a detector using the wall clock.
func NewStateDetector() *StateDetector {
	return NewStateDetectorWithClock(time.Now)
}

// NewStateDetectorWithClock returns a detector with an injectable clock for tests.
func NewStateDetectorWithClock(clock func() time.Time) *StateDetector {
	if clock == nil {
		clock = time.Now
	}
	return &StateDetector{now: clock, state: StateUnknown, source: SignalNone}
}

// Reset clears all cached observations and debounce counters.
func (d *StateDetector) Reset() {
	d.haveSeq = false
	d.lastSeq = 0
	d.lastOSC = ""
	d.cachedRaw, d.cachedSrc, d.cachedSum = StateUnknown, SignalNone, ""
	d.state, d.source, d.summary = StateUnknown, SignalNone, ""
	d.idleCount = 0
	d.idleSince = time.Time{}
}

// State returns the last committed state and source.
func (d *StateDetector) State() (AgentState, SignalSource) {
	return d.state, d.source
}

func (d *StateDetector) resetIdle() {
	d.idleCount = 0
	d.idleSince = time.Time{}
}

// Observe feeds one sampled frame and returns the committed state.
//
// Precedence: hook signals are authoritative and immediate; blocked PTY
// matches are immediate; working -> idle requires DetectDebounceSamples
// consecutive idle samples and never takes longer than DetectDebounceMax;
// no known feature yields (StateUnknown, SignalNone).
func (d *StateDetector) Observe(in DetectInput) DetectResult {
	if d.now == nil {
		d.now = time.Now
	}
	now := d.now()

	if st, ok := hookState(in.OSCState, in.OSCSummary); ok {
		d.resetIdle()
		d.cacheFrame(in, st, SignalHook, in.OSCSummary)
		d.state, d.source, d.summary = st, SignalHook, in.OSCSummary
		return DetectResult{State: st, Source: SignalHook, Summary: in.OSCSummary}
	}

	if !d.haveSeq || in.Seq != d.lastSeq || in.OSCState != d.lastOSC {
		raw, src, sum := DetectFromLines(in.Bottom)
		d.cacheFrame(in, raw, src, sum)
	}

	raw, src, sum := d.cachedRaw, d.cachedSrc, d.cachedSum
	if raw == StateBlocked {
		d.resetIdle()
		d.state, d.source, d.summary = StateBlocked, src, sum
		return DetectResult{State: StateBlocked, Source: src, Summary: sum}
	}
	if d.state == StateWorking && raw == StateIdle {
		if d.idleCount == 0 {
			d.idleSince = now
		}
		d.idleCount++
		if d.idleCount < DetectDebounceSamples && now.Sub(d.idleSince) < DetectDebounceMax {
			return DetectResult{State: d.state, Source: d.source, Summary: d.summary}
		}
		d.resetIdle()
		d.state, d.source, d.summary = StateIdle, src, sum
		return DetectResult{State: StateIdle, Source: src, Summary: sum}
	}

	d.resetIdle()
	d.state, d.source, d.summary = raw, src, sum
	return DetectResult{State: raw, Source: src, Summary: sum}
}

func (d *StateDetector) cacheFrame(in DetectInput, raw AgentState, src SignalSource, sum string) {
	d.haveSeq = true
	d.lastSeq = in.Seq
	d.lastOSC = in.OSCState
	d.cachedRaw, d.cachedSrc, d.cachedSum = raw, src, sum
}

// DisplayState derives the view-layer state: a non-focused session that
// transitioned from working to idle with unread output is shown as done.
func DisplayState(base AgentState, focused, unread bool) AgentState {
	if base == StateIdle && !focused && unread {
		return StateDone
	}
	return base
}
