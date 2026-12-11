package mux

import (
	"bytes"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

const statusReply = "\x1b]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth\x1b\\"

type screen struct {
	mu sync.Mutex
	vt *vt.Emulator

	statuses map[string]string
	probe    bool
	modes    inputModes
}

type inputModes struct {
	cursorKeys, keypad, paste, focus bool
}

func newScreen(cols, rows int) *screen {
	s := &screen{vt: vt.NewEmulator(cols, rows), statuses: make(map[string]string)}
	s.vt.SetScrollbackSize(1000)
	s.vt.RegisterOscHandler(7501, s.reportStatus)
	// Keep hyperlinks confined to the virtual terminal, like titles and clipboard requests.
	s.vt.RegisterOscHandler(8, func([]byte) bool { return true })
	s.vt.SetCallbacks(vt.Callbacks{
		EnableMode:  func(mode ansi.Mode) { s.inputMode(mode, true) },
		DisableMode: func(mode ansi.Mode) { s.inputMode(mode, false) },
	})
	s.vt.RegisterEscHandler(int('c'), func() bool {
		s.modes = inputModes{}
		return false
	})
	return s
}

func (s *screen) inputMode(mode ansi.Mode, enabled bool) {
	switch mode {
	case ansi.ModeCursorKeys:
		s.modes.cursorKeys = enabled
	case ansi.ModeNumericKeypad:
		s.modes.keypad = enabled
	case ansi.ModeBracketedPaste:
		s.modes.paste = enabled
	case ansi.ModeFocusEvent:
		s.modes.focus = enabled
	}
}

func (s *screen) reportStatus(data []byte) bool {
	payload, ok := bytes.CutPrefix(data, []byte("7501;"))
	if !ok || len(payload) > 4096 {
		return true
	}
	if bytes.Equal(payload, []byte("?")) {
		s.probe = true
		return true
	}
	var id, state string
	for field := range strings.SplitSeq(string(payload), ":") {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "state":
			state = value
		case "id":
			id = value
		}
	}
	switch state {
	case "clear":
		if id == "" {
			clear(s.statuses)
		} else {
			delete(s.statuses, id)
		}
	case "idle", "working", "done", "blocked", "error":
		if _, exists := s.statuses[id]; exists || len(s.statuses) < 64 || id == "" {
			s.statuses[id] = state
		}
	}
	return true
}

func (s *screen) status() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	rank := map[string]int{"idle": 1, "done": 2, "working": 3, "blocked": 4, "error": 5}
	var reported string
	for _, state := range s.statuses {
		if rank[state] > rank[reported] {
			reported = state
		}
	}
	return reported
}

func (s *screen) write(data []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.vt.Write(data)
	probe := s.probe
	s.probe = false
	return probe
}

func (s *screen) resize(cols, rows int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.vt.Resize(cols, rows)
}

type paneFrame struct {
	lines        []string
	cursorX      int
	cursorY      int
	cursorHidden bool
	modes        inputModes
}

func (s *screen) frame() paneFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	pos := s.vt.CursorPosition()
	return paneFrame{
		lines: strings.Split(s.vt.Render(), "\n"), cursorX: pos.X, cursorY: pos.Y,
		cursorHidden: s.vt.CursorHidden(), modes: s.modes,
	}
}
