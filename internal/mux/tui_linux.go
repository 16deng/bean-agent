package mux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/16deng/bean-agent/internal/workspace"
	"github.com/rivo/uniseg"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

const (
	prefix      = 7 // Ctrl+G
	maxSessions = 32
	enterScreen = "\x1b[?1049h\x1b[?25l\x1b[?7;1;1004;2004l\x1b>\x1b[2J"
	leaveScreen = "\x1b[0m\x1b[?25h\x1b[?7h\x1b[?1049l"
)

type layout struct {
	cols, rows, sidebarCols int
}

func terminalLayout(fd int) (layout, error) {
	cols, rows, err := term.GetSize(fd)
	if err != nil {
		return layout{}, err
	}
	if cols == 0 || rows == 0 {
		return layout{}, errors.New("bean mux requires a terminal with a window size")
	}
	cols = min(cols, 512)
	return layout{cols: cols, rows: min(rows, 240), sidebarCols: min(30, cols/3)}, nil
}

func (l layout) paneCols() int { return max(1, l.cols-l.sidebarCols-1) }

type desktop struct {
	root, dir string
	layout
	sessions []*session
	active   int
	first    *session
	launch   [][]string
	choice   int
	sidebar  bool
	picker   bool
	notice   string
	escape   int
	changed  chan struct{}

	previous []string
	lastMode inputModes
}

func run(input, output *os.File, argv []string) error {
	inFD, outFD := int(input.Fd()), int(output.Fd())
	for _, fd := range []int{inFD, outFD} {
		group, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		if err != nil || group != unix.Getpgrp() {
			return errors.New("bean mux requires a foreground terminal")
		}
	}
	initial, err := terminalLayout(outFD)
	if err != nil {
		return err
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	root, err := workspace.Repository(ctx, dir)
	cancel()
	if err != nil {
		return fmt.Errorf("bean mux requires a Git worktree: %w", err)
	}

	raw, err := term.MakeRaw(inFD)
	if err != nil {
		return err
	}
	defer term.Restore(inFD, raw)
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, unix.SIGWINCH, unix.SIGTERM, unix.SIGHUP, os.Interrupt)
	defer signal.Stop(signals)

	d := &desktop{root: root, dir: dir, layout: initial, launch: launchOptions(argv),
		sidebar: true, picker: len(argv) == 0, changed: make(chan struct{}, 1)}
	defer func() {
		for _, s := range d.sessions {
			s.close()
		}
	}()
	if len(argv) > 0 {
		if err := d.start(argv); err != nil {
			return err
		}
	}
	defer func() { _, _ = io.WriteString(output, modeChanges(inputModes{}, d.lastMode)+leaveScreen) }()
	if _, err := io.WriteString(output, enterScreen); err != nil {
		return err
	}
	return d.loop(inFD, outFD, output, signals)
}

func launchOptions(argv []string) [][]string {
	shell := os.Getenv("SHELL")
	if _, err := exec.LookPath(shell); err != nil {
		shell = "/bin/sh"
	}
	options := [][]string{{shell, "-i"}}
	for _, name := range []string{"agy", "codex", "claude", "codebuddy", "pi", "opencode"} {
		if _, err := exec.LookPath(name); err == nil {
			options = append(options, []string{name})
		}
	}
	if len(argv) != 0 {
		options = append(options, argv)
	}
	return options
}

func (d *desktop) notify() {
	select {
	case d.changed <- struct{}{}:
	default:
	}
}

func (d *desktop) start(argv []string) error {
	if len(d.sessions) >= maxSessions {
		return fmt.Errorf("会话已达上限（%d）", maxSessions)
	}
	s, err := startSession(d.dir, argv, d.paneCols(), d.rows, d.notify)
	if err != nil {
		return err
	}
	if d.first == nil {
		d.first = s
	}
	d.sessions = append(d.sessions, s)
	d.active = len(d.sessions) - 1
	d.sidebar, d.picker = false, false
	return nil
}

func (d *desktop) loop(inFD, outFD int, output io.Writer, signals <-chan os.Signal) error {
	var input [4096]byte
	poll := []unix.PollFd{{Fd: int32(inFD), Events: unix.POLLIN}}
	nextStatus := time.Time{}
	d.notify()
	for {
		dirty := false
		select {
		case sig := <-signals:
			if sig != unix.SIGWINCH {
				return nil
			}
			if size, err := terminalLayout(outFD); err == nil && size != d.layout {
				d.layout, d.previous = size, nil
				for _, s := range d.sessions {
					s.resize(d.paneCols(), d.rows)
				}
				dirty = true
			}
		default:
		}
		select {
		case <-d.changed:
			dirty = true
		default:
		}
		now := time.Now()
		if dirty || now.After(nextStatus) {
			if err := d.paint(output, now); err != nil {
				return err
			}
			nextStatus = now.Add(250 * time.Millisecond)
		}
		if _, err := unix.Poll(poll, 35); err != nil {
			if err == unix.EINTR {
				continue
			}
			return err
		}
		if poll[0].Revents != 0 {
			n, err := unix.Read(inFD, input[:])
			if err == unix.EINTR {
				continue
			}
			if n <= 0 {
				return err
			}
			if d.handle(input[:n]) {
				return nil
			}
			d.notify()
		}
	}
}

func (d *desktop) current() *session {
	if len(d.sessions) == 0 {
		return nil
	}
	return d.sessions[d.active]
}

func (d *desktop) handle(input []byte) (quit bool) {
	for len(input) > 0 {
		if !d.sidebar {
			n := bytes.IndexByte(input, prefix)
			if n < 0 {
				n = len(input)
			}
			if n > 0 {
				if err := d.current().send(input[:n]); err != nil {
					d.notice = err.Error()
				}
				input = input[n:]
				continue
			}
		}
		key := input[0]
		input = input[1:]
		if key == prefix {
			d.escape = 0
			switch {
			case d.picker:
				d.picker = false
			case d.sidebar && d.current() != nil:
				d.sidebar = false
			default:
				d.sidebar = true
			}
			continue
		}
		if d.navigate(key) {
			return true
		}
	}
	return false
}

func (d *desktop) navigate(key byte) (quit bool) {
	if key == 27 {
		d.escape = 1
		return false
	}
	if d.escape == 1 {
		d.escape = 0
		if key == '[' || key == 'O' {
			d.escape = 2
		}
		return false
	}
	if d.escape == 2 {
		if key >= 0x40 && key <= 0x7e {
			d.escape = 0
			switch key {
			case 'A':
				d.move(-1)
			case 'B':
				d.move(1)
			}
		}
		return false
	}
	d.notice = ""
	switch key {
	case 'k':
		d.move(-1)
	case 'j':
		d.move(1)
	case 'n':
		d.picker, d.choice = true, 0
	case '\r', '\n':
		if d.picker {
			if err := d.start(d.launch[d.choice]); err != nil {
				d.notice = err.Error()
			}
		} else if d.current() != nil {
			d.sidebar = false
		}
	case 'x':
		if s := d.current(); !d.picker && s != nil {
			s.close()
			if s == d.first {
				d.first = nil
			}
			d.sessions = append(d.sessions[:d.active], d.sessions[d.active+1:]...)
			d.active = max(0, min(d.active, len(d.sessions)-1))
		}
	case 'q':
		return true
	}
	return false
}

func (d *desktop) move(delta int) {
	if d.picker {
		d.choice = max(0, min(d.choice+delta, len(d.launch)-1))
	} else {
		d.active = max(0, min(d.active+delta, len(d.sessions)-1))
	}
}

func (d *desktop) sidebarLines(now time.Time) []string {
	lines := make([]string, d.rows)
	lines[0] = "\x1b[1m" + fit(filepath.Base(d.root), d.sidebarCols) + "\x1b[0m"
	capacity := max(0, d.rows-4)
	first := min(len(d.sessions), max(0, d.active-capacity+1))
	colours := [...]string{"", "90", "32", "36", "33"}
	for row, s := range d.sessions[first:min(len(d.sessions), first+capacity)] {
		marker := " "
		if first+row == d.active {
			marker = "›"
		}
		label := s.label
		if s == d.first {
			label = "主 " + label
		}
		state, colour := s.displayState(now)
		legend := " " + state
		name := fit(label, max(0, d.sidebarCols-4-uniseg.StringWidth(legend)))
		lines[row+1] = marker + " \x1b[" + colours[colour] + "m●\x1b[0m " + name + legend
	}
	if d.rows >= 5 {
		relative, _ := filepath.Rel(d.root, d.dir)
		lines[d.rows-3] = fit("目录 "+relative, d.sidebarCols)
		lines[d.rows-2] = fit("Ctrl+G 切换焦点", d.sidebarCols)
		if d.notice != "" && !d.picker {
			lines[d.rows-1] = fit(d.notice, d.sidebarCols)
		} else if d.sidebar {
			lines[d.rows-1] = fit("n 新建  x 关闭  q 退出", d.sidebarCols)
		}
	}
	return lines
}

func (d *desktop) pane() paneFrame {
	if d.picker {
		lines := []string{fit("启动会话  ↑/↓ 选择  Enter 确定", d.paneCols())}
		capacity := max(1, d.rows-3)
		first := max(0, d.choice-capacity+1)
		for row, argv := range d.launch[first:min(len(d.launch), first+capacity)] {
			marker := "  "
			if first+row == d.choice {
				marker = "› "
			}
			lines = append(lines, fit(marker+strings.Join(argv, " "), d.paneCols()))
		}
		if d.notice != "" {
			lines = append(lines, fit(d.notice, d.paneCols()))
		}
		return paneFrame{lines: lines, cursorHidden: true}
	}
	if s := d.current(); s != nil {
		return s.screen.frame()
	}
	return paneFrame{lines: []string{fit("按 n 新建会话", d.paneCols())}, cursorHidden: true}
}

func (d *desktop) paint(output io.Writer, now time.Time) error {
	frame := d.pane()
	side := d.sidebarLines(now)
	var b strings.Builder
	modes := frame.modes
	if d.sidebar {
		modes = inputModes{}
	}
	b.WriteString(modeChanges(modes, d.lastMode))
	d.lastMode = modes
	if d.previous == nil {
		b.WriteString("\x1b[2J")
		d.previous = make([]string, d.rows)
	}
	for row, left := range side {
		var right string
		if row < len(frame.lines) {
			right = frame.lines[row]
		}
		if d.cols < 42 || d.rows < 6 {
			left, right = "", ""
			if row == 0 {
				left = fit("请扩大终端窗口 · Ctrl+G q 退出", d.cols)
			}
		}
		line := left + fmt.Sprintf("\x1b[%d;%dH\x1b[90m│\x1b[0m", row+1, d.sidebarCols+1) + right
		if d.cols < 42 || d.rows < 6 {
			line = left
		}
		if line != d.previous[row] {
			fmt.Fprintf(&b, "\x1b[?25l\x1b[%d;1H\x1b[0m\x1b[2K%s\x1b[0m", row+1, line)
			d.previous[row] = line
		}
	}
	if d.sidebar || frame.cursorHidden || d.cols < 42 || d.rows < 6 {
		b.WriteString("\x1b[?25l")
	} else {
		fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[?25h", frame.cursorY+1, frame.cursorX+d.sidebarCols+2)
	}
	_, err := io.WriteString(output, b.String())
	return err
}

func modeChanges(next, previous inputModes) string {
	var b strings.Builder
	if next.cursorKeys != previous.cursorKeys {
		if next.cursorKeys {
			b.WriteString("\x1b[?1h")
		} else {
			b.WriteString("\x1b[?1l")
		}
	}
	if next.keypad != previous.keypad {
		if next.keypad {
			b.WriteString("\x1b=")
		} else {
			b.WriteString("\x1b>")
		}
	}
	if next.paste != previous.paste {
		if next.paste {
			b.WriteString("\x1b[?2004h")
		} else {
			b.WriteString("\x1b[?2004l")
		}
	}
	if next.focus != previous.focus {
		if next.focus {
			b.WriteString("\x1b[?1004h")
		} else {
			b.WriteString("\x1b[?1004l")
		}
	}
	return b.String()
}

func fit(label string, width int) string {
	label = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return ' '
		}
		return r
	}, label)
	var b strings.Builder
	for parts := uniseg.NewGraphemes(label); parts.Next(); {
		width -= parts.Width()
		if width < 0 {
			break
		}
		b.WriteString(parts.Str())
	}
	return b.String()
}
