package mux

import (
	"strings"
	"testing"
)

func TestScreenRendersRegionsStylesAndWideCells(t *testing.T) {
	s := newScreen(12, 5)
	defer s.vt.Close()
	s.write([]byte("fixed\x1b[2;4r\x1b[2;1Hone\r\ntwo\r\nthree\r\n"))
	s.write([]byte("\x1b[4;1H\x1b[31m中\x1b[0m!"))
	frame := s.frame()
	if !strings.Contains(frame.lines[0], "fixed") || !strings.Contains(frame.lines[1], "two") {
		t.Fatalf("scroll region changed the wrong lines: %q", frame.lines)
	}
	if !strings.Contains(frame.lines[3], "\x1b[31m中") || frame.cursorX != 3 {
		t.Fatalf("wide styled cell was rendered at the wrong width: %+v", frame)
	}
	s.write([]byte("\x1b[?1049h\x1b[?1;2004h\x1b[?25lalt"))
	frame = s.frame()
	if !strings.Contains(strings.Join(frame.lines, ""), "alt") ||
		!frame.cursorHidden || !frame.modes.cursorKeys || !frame.modes.paste {
		t.Fatalf("alternate screen or input modes were lost: %+v", frame)
	}
	s.write([]byte("\x1b[?1049l"))
	if got := s.frame(); !strings.Contains(got.lines[0], "fixed") {
		t.Fatalf("main screen was lost: %q", got.lines)
	}
}

func TestScreenStatusUsesCompleteReports(t *testing.T) {
	s := newScreen(30, 10)
	defer s.vt.Close()
	if s.write([]byte("\x1b]7501;?")) {
		t.Fatal("partial probe detected before terminator")
	}
	if !s.write([]byte("\x1b\\")) {
		t.Fatal("OSC 7501 capability probe was missed")
	}
	s.write([]byte("\x1b]7501;id=job:state=working\a\x1b]7501;state=blocked:kind=permission\x1b\\"))
	if got := s.status(); got != "blocked" {
		t.Fatalf("aggregate status = %q, want blocked", got)
	}
	s.write([]byte("\x1b]7501;state=invalid\a"))
	if got := s.status(); got != "blocked" {
		t.Fatalf("invalid status changed state to %q", got)
	}
	s.write([]byte("\x1b]7501;state=clear\a"))
	if got := s.status(); got != "" {
		t.Fatalf("clear left status %q", got)
	}
	s.write([]byte("\x1b]52;c;YQ==\a\x1b]8;;https://example.com\aTXT\x1b]8;;\a"))
	if got := strings.Join(s.frame().lines, ""); !strings.Contains(got, "TXT") || strings.Contains(got, "\x1b]") {
		t.Fatalf("terminal OSC escaped into the composed frame: %q", got)
	}
}
