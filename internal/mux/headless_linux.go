//go:build linux

package mux

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// HeadlessSpec describes one PTY-hosted native CLI without a TUI.
type HeadlessSpec struct {
	ID   string
	Name string
	Role string // defaults to "worker"
	Dir  string
	Argv []string
	Env  []string
	Rows int
	Cols int
	// Attach exposes this PTY on a private Unix socket under the session Name
	// so `bean-worker attach <Name>` can drive it over local SSH.
	Attach bool
}

// HeadlessStatus is a point-in-time snapshot of a headless PTY session.
type HeadlessStatus struct {
	State    AgentState
	Source   SignalSource
	Summary  string
	Rows     int
	Cols     int
	Exited   bool
	ExitCode int
}

// HeadlessSession owns a PTY-backed Session plus layered state sampling. It is
// shared by bean-worker (headless execution) and attach hosts; it never renders
// a TUI or writes into the business repository.
type HeadlessSession struct {
	session   *Session
	detector  *StateDetector
	attach    *headlessAttachHost
	stop      chan struct{}
	loopDone  chan struct{}
	closeOnce sync.Once

	mu     sync.Mutex
	status HeadlessStatus
}

// StartHeadlessSession launches argv inside a fresh PTY and samples layered
// agent state every 100ms so blocked prompts are observable within 2 seconds.
func StartHeadlessSession(spec HeadlessSpec) (*HeadlessSession, error) {
	if len(spec.Argv) == 0 || strings.TrimSpace(spec.Argv[0]) == "" {
		return nil, errors.New("headless session command is empty")
	}
	if strings.TrimSpace(spec.ID) == "" {
		spec.ID = "headless"
	}
	if strings.TrimSpace(spec.Name) == "" {
		spec.Name = spec.ID
	}
	if strings.TrimSpace(spec.Role) == "" {
		spec.Role = "worker"
	}
	if spec.Rows == 0 {
		spec.Rows = 24
	}
	if spec.Cols == 0 {
		spec.Cols = 80
	}
	if spec.Rows < 1 || spec.Rows > 500 || spec.Cols < 1 || spec.Cols > 1000 {
		return nil, errors.New("headless session geometry out of range")
	}
	sess, err := StartSessionWithEnv(spec.ID, spec.Name, spec.Role, spec.Dir, spec.Argv, spec.Env, spec.Rows, spec.Cols, nil)
	if err != nil {
		return nil, err
	}
	h := &HeadlessSession{
		session:  sess,
		detector: NewStateDetector(),
		stop:     make(chan struct{}),
		loopDone: make(chan struct{}),
		status: HeadlessStatus{
			State: StateUnknown, Source: SignalNone, Rows: spec.Rows, Cols: spec.Cols,
		},
	}
	h.sample()
	go h.loop()
	if spec.Attach {
		host, attachErr := startHeadlessAttach(h, spec.Name)
		if attachErr != nil {
			_ = h.Close()
			return nil, attachErr
		}
		h.attach = host
	}
	return h, nil
}

func (h *HeadlessSession) sample() {
	_, oscState, oscSummary := h.session.VT.Meta()
	res := h.detector.Observe(DetectInput{
		Seq:        h.session.VT.ContentSeq(),
		OSCState:   oscState,
		OSCSummary: oscSummary,
		Bottom:     h.session.VT.BottomLines(8),
	})
	exited := h.session.Exited()
	code := h.session.ExitCode()
	h.mu.Lock()
	h.status.State, h.status.Source, h.status.Summary = res.State, res.Source, res.Summary
	h.status.Exited, h.status.ExitCode = exited, code
	h.mu.Unlock()
}

func (h *HeadlessSession) loop() {
	defer close(h.loopDone)
	ticker := time.NewTicker(DetectDebounceInterval)
	defer ticker.Stop()
	for {
		select {
		case <-h.stop:
			return
		case <-ticker.C:
			h.sample()
		}
	}
}

// Status returns the latest sampled status snapshot.
func (h *HeadlessSession) Status() HeadlessStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status
}

// Done closes when the child process exits.
func (h *HeadlessSession) Done() <-chan struct{} {
	return h.session.done
}

// WriteInput forwards raw bytes to the PTY.
func (h *HeadlessSession) WriteInput(data []byte) error {
	return h.session.WriteInput(data)
}

// Attached reports whether an interactive operator is currently attached to
// this headless PTY over the local attach socket.
func (h *HeadlessSession) Attached() bool {
	if h == nil || h.attach == nil {
		return false
	}
	h.attach.clientMu.Lock()
	defer h.attach.clientMu.Unlock()
	return h.attach.active != nil
}

// Resize updates the PTY dimensions and reported status geometry.
func (h *HeadlessSession) Resize(rows, cols int) error {
	if rows < 1 || rows > 500 || cols < 1 || cols > 1000 {
		return fmt.Errorf("headless resize out of range: %dx%d", rows, cols)
	}
	if err := h.session.Resize(rows, cols); err != nil {
		return err
	}
	h.mu.Lock()
	h.status.Rows, h.status.Cols = rows, cols
	h.mu.Unlock()
	return nil
}

// Close stops status sampling and terminates the PTY session.
func (h *HeadlessSession) Close() error {
	if h == nil {
		return nil
	}
	h.closeOnce.Do(func() {
		if h.attach != nil {
			h.attach.close()
		}
		close(h.stop)
		<-h.loopDone
		h.session.Close()
	})
	return nil
}

// ExitCode returns the child exit code after exit.
func (h *HeadlessSession) ExitCode() int {
	return h.session.ExitCode()
}
