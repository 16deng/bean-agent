//go:build linux

package mux

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"
)

type focusMode uint8

const (
	focusTerminal focusMode = iota
	focusSidebar
	focusNewSession
)

type workerSpec struct {
	name string
	argv []string
}

// Command runs `bean mux [--main CMD] [--worker NAME:CMD]...`.
func Command(args []string, input *os.File, output, diagnostics io.Writer) error {
	var mainCmd string
	var workers []workerSpec
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			fmt.Fprintln(output, "usage: bean mux [--main COMMAND] [--worker NAME:COMMAND]...")
			return nil
		case "--main":
			if i+1 >= len(args) {
				return errors.New("--main requires a command")
			}
			i++
			mainCmd = args[i]
		case "--worker":
			if i+1 >= len(args) {
				return errors.New("--worker requires NAME:COMMAND")
			}
			i++
			name, cmdStr, ok := strings.Cut(args[i], ":")
			if !ok || strings.TrimSpace(name) == "" || strings.TrimSpace(cmdStr) == "" {
				return errors.New("--worker must be formatted as NAME:COMMAND")
			}
			workers = append(workers, workerSpec{name: strings.TrimSpace(name), argv: splitCommand(cmdStr)})
		default:
			return fmt.Errorf("unknown bean mux argument %q", args[i])
		}
	}

	outFile, ok := output.(*os.File)
	if input == nil || !ok || !term.IsTerminal(int(input.Fd())) || !term.IsTerminal(int(outFile.Fd())) {
		return errors.New("bean mux requires an interactive terminal")
	}

	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	discovered := DiscoverCLIs()
	var mainArgv []string
	var mainLabel string
	if strings.TrimSpace(mainCmd) != "" {
		mainArgv = splitCommand(mainCmd)
		mainLabel = filepath.Base(mainArgv[0])
	} else {
		mainArgv = []string{discovered[0].Path}
		mainLabel = discovered[0].Label
	}

	app := &muxApp{
		in:         input,
		out:        outFile,
		dir:        dir,
		project:    filepath.Base(dir),
		branch:     gitBranch(dir),
		discovered: discovered,
		focus:      focusTerminal,
		redrawCh:   make(chan struct{}, 1),
	}
	return app.run(mainLabel, mainArgv, workers)
}

type muxApp struct {
	in         *os.File
	out        *os.File
	dir        string
	project    string
	branch     string
	discovered []DiscoveredCLI

	mu         sync.Mutex
	rows       int
	cols       int
	sessions   []*Session
	selected   int
	focus      focusMode
	pickerIdx  int
	nextWorker int
	statusMsg  string

	redrawCh chan struct{}
}

func (a *muxApp) triggerRedraw() {
	select {
	case a.redrawCh <- struct{}{}:
	default:
	}
}

func (a *muxApp) paneGeometry() (sidebarW, paneRow, paneCol, paneRows, paneCols int) {
	cols := max(20, a.cols)
	rows := max(6, a.rows)
	sidebarW = 26
	if cols < 68 {
		if a.focus == focusSidebar || a.focus == focusNewSession {
			sidebarW = min(26, cols-4)
		} else {
			sidebarW = 0
		}
	}
	paneRow = 2 // 1-indexed (row 1 is header)
	paneRows = max(1, rows-1)
	if sidebarW > 0 {
		paneCol = sidebarW + 2 // 1-indexed after divider
		paneCols = max(1, cols-sidebarW-1)
	} else {
		paneCol = 1
		paneCols = cols
	}
	return
}

func (a *muxApp) run(mainLabel string, mainArgv []string, workers []workerSpec) error {
	fd := int(a.in.Fd())
	cols, rows, err := term.GetSize(int(a.out.Fd()))
	if err != nil || cols <= 0 || rows <= 0 {
		cols, rows = 80, 24
	}
	a.rows, a.cols = rows, cols

	_, _, _, paneRows, paneCols := a.paneGeometry()
	mainSess, err := StartSession("main", "main ("+mainLabel+")", "main", a.dir, mainArgv, paneRows, paneCols, a.triggerRedraw)
	if err != nil {
		return err
	}
	a.sessions = append(a.sessions, mainSess)
	for _, w := range workers {
		a.nextWorker++
		id := fmt.Sprintf("w-%d", a.nextWorker)
		ws, err := StartSession(id, w.name, "worker", a.dir, w.argv, paneRows, paneCols, a.triggerRedraw)
		if err != nil {
			a.closeAll()
			return err
		}
		a.sessions = append(a.sessions, ws)
	}
	defer a.closeAll()

	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.WriteString(a.out, "\x1b[?25h\x1b[0m\x1b[?1049l")
		_ = term.Restore(fd, oldState)
	}()
	_, _ = io.WriteString(a.out, "\x1b[?1049h\x1b[2J")

	winch := make(chan os.Signal, 2)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)

	quitSig := make(chan os.Signal, 1)
	signal.Notify(quitSig, syscall.SIGTERM)
	defer signal.Stop(quitSig)

	keyCh := make(chan []byte, 16)
	stopInput := make(chan struct{})
	defer close(stopInput)
	go func() {
		var buf [256]byte
		for {
			n, err := a.in.Read(buf[:])
			if n > 0 {
				chunk := append([]byte(nil), buf[:n]...)
				select {
				case keyCh <- chunk:
				case <-stopInput:
					return
				}
			}
			if err != nil {
				close(keyCh)
				return
			}
		}
	}()

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	a.render()

	for {
		select {
		case <-quitSig:
			return nil
		case <-winch:
			if c, r, err := term.GetSize(int(a.out.Fd())); err == nil && c > 0 && r > 0 {
				a.mu.Lock()
				a.rows, a.cols = r, c
				_, _, _, pr, pc := a.paneGeometry()
				for _, s := range a.sessions {
					_ = s.Resize(pr, pc)
				}
				a.mu.Unlock()
				a.render()
			}
		case <-a.redrawCh:
			a.render()
		case <-ticker.C:
			a.render()
		case chunk, ok := <-keyCh:
			if !ok {
				return nil
			}
			if a.handleInput(chunk) {
				return nil
			}
			a.render()
		}
	}
}

func (a *muxApp) closeAll() {
	a.mu.Lock()
	sessions := append([]*Session(nil), a.sessions...)
	a.sessions = nil
	a.mu.Unlock()
	for _, s := range sessions {
		s.Close()
	}
}

// handleInput returns true if the user requested to quit.
func (a *muxApp) handleInput(data []byte) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.statusMsg = ""

	// Global quit: Ctrl+Q (0x11)
	if len(data) == 1 && data[0] == 0x11 {
		return true
	}

	// Global sidebar toggle: Ctrl+G (0x07)
	if len(data) == 1 && data[0] == 0x07 {
		if a.focus == focusTerminal {
			a.focus = focusSidebar
		} else {
			a.focus = focusTerminal
		}
		a.resizeAllLocked()
		return false
	}

	switch a.focus {
	case focusTerminal:
		if a.selected >= 0 && a.selected < len(a.sessions) {
			_ = a.sessions[a.selected].WriteInput(data)
		}
		return false

	case focusSidebar:
		return a.handleSidebarInputLocked(data)

	case focusNewSession:
		a.handlePickerInputLocked(data)
		return false
	}
	return false
}

func (a *muxApp) handleSidebarInputLocked(data []byte) bool {
	s := string(data)
	switch s {
	case "q":
		return true
	case "\r", "\n", "\x1b":
		a.focus = focusTerminal
		a.resizeAllLocked()
	case "j", "\x1b[B":
		if a.selected < len(a.sessions)-1 {
			a.selected++
		}
	case "k", "\x1b[A":
		if a.selected > 0 {
			a.selected--
		}
	case "m":
		a.selected = 0
		a.focus = focusTerminal
		a.resizeAllLocked()
	case "n":
		a.pickerIdx = 0
		a.focus = focusNewSession
	case "x":
		if a.selected > 0 && a.selected < len(a.sessions) {
			target := a.sessions[a.selected]
			a.sessions = append(a.sessions[:a.selected], a.sessions[a.selected+1:]...)
			if a.selected >= len(a.sessions) {
				a.selected = len(a.sessions) - 1
			}
			go target.Close()
			a.statusMsg = "closed " + target.Name
		} else {
			a.statusMsg = "main session stays open"
		}
	}
	return false
}

func (a *muxApp) handlePickerInputLocked(data []byte) {
	s := string(data)
	switch s {
	case "\x1b", "q":
		a.focus = focusSidebar
	case "j", "\x1b[B":
		if a.pickerIdx < len(a.discovered)-1 {
			a.pickerIdx++
		}
	case "k", "\x1b[A":
		if a.pickerIdx > 0 {
			a.pickerIdx--
		}
	case "\r", "\n":
		if a.pickerIdx >= 0 && a.pickerIdx < len(a.discovered) {
			cli := a.discovered[a.pickerIdx]
			a.nextWorker++
			id := fmt.Sprintf("w-%d", a.nextWorker)
			name := fmt.Sprintf("%s-%d", cli.Label, a.nextWorker)
			_, _, _, pr, pc := a.paneGeometry()
			sess, err := StartSession(id, name, "worker", a.dir, []string{cli.Path}, pr, pc, a.triggerRedraw)
			if err != nil {
				a.statusMsg = "start failed: " + err.Error()
				a.focus = focusSidebar
				return
			}
			a.sessions = append(a.sessions, sess)
			a.selected = len(a.sessions) - 1
			a.focus = focusTerminal
			a.resizeAllLocked()
		}
	}
}

func (a *muxApp) resizeAllLocked() {
	_, _, _, pr, pc := a.paneGeometry()
	for _, s := range a.sessions {
		_ = s.Resize(pr, pc)
	}
}

func (a *muxApp) render() {
	a.mu.Lock()
	rows, cols := a.rows, a.cols
	sidebarW, paneRow, paneCol, paneRows, paneCols := a.paneGeometry()
	focus := a.focus
	selected := a.selected
	pickerIdx := a.pickerIdx
	statusMsg := a.statusMsg
	sessions := append([]*Session(nil), a.sessions...)
	discovered := append([]DiscoveredCLI(nil), a.discovered...)
	a.mu.Unlock()

	var active *Session
	if selected >= 0 && selected < len(sessions) {
		active = sessions[selected]
	}

	var b strings.Builder
	b.Grow(rows * cols * 2)
	b.WriteString("\x1b[?25l") // hide cursor during paint

	// Row 1: Minimalist Header Bar
	b.WriteString("\x1b[1;1H\x1b[0m\x1b[7m")
	activeLabel := "none"
	if active != nil {
		st, sum := active.Status()
		if sum != "" {
			activeLabel = fmt.Sprintf("%s (%s: %s)", active.Name, st, sum)
		} else {
			activeLabel = fmt.Sprintf("%s (%s)", active.Name, st)
		}
	}
	focusTag := "TERM"
	if focus != focusTerminal {
		focusTag = "SIDEBAR"
	}
	header := fmt.Sprintf(" bean · %s  │  %s  │  [%s]  ^G sidebar · ^Q quit", a.project, activeLabel, focusTag)
	if statusMsg != "" {
		header = fmt.Sprintf(" bean · %s  │  %s", a.project, sanitizeOneLine(statusMsg))
	}
	b.WriteString(padClipASCII(header, cols))
	b.WriteString("\x1b[0m")

	// Prepare sidebar lines
	var sidebarLines []string
	if sidebarW > 0 {
		sidebarLines = buildSidebar(sidebarW, paneRows, sessions, selected, focus, pickerIdx, discovered, a.branch)
	}

	// Render active terminal snapshot
	var snap VTSnapshot
	if active != nil {
		snap = active.VT.Snapshot()
	}

	for r := 0; r < paneRows; r++ {
		termRow := paneRow + r
		if sidebarW > 0 {
			fmt.Fprintf(&b, "\x1b[%d;1H\x1b[0m", termRow)
			if r < len(sidebarLines) {
				b.WriteString(sidebarLines[r])
			} else {
				b.WriteString(strings.Repeat(" ", sidebarW))
			}
			if focus != focusTerminal {
				b.WriteString("\x1b[0;36m│\x1b[0m")
			} else {
				b.WriteString("\x1b[0;90m│\x1b[0m")
			}
		}
		fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[0m", termRow, paneCol)
		if r < len(snap.Lines) {
			b.WriteString(snap.Lines[r])
		} else {
			b.WriteString(strings.Repeat(" ", paneCols))
		}
		b.WriteString("\x1b[0m\x1b[K")
	}

	// Restore real cursor inside right pane when terminal is focused
	if focus == focusTerminal && active != nil && snap.ShowCursor {
		curR := paneRow + clampInt(snap.CursorRow, 0, paneRows-1)
		curC := paneCol + clampInt(snap.CursorCol, 0, paneCols-1)
		fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[?25h", curR, curC)
	}

	_, _ = io.WriteString(a.out, b.String())
}

func buildSidebar(width, height int, sessions []*Session, selected int, focus focusMode, pickerIdx int, discovered []DiscoveredCLI, branch string) []string {
	lines := make([]string, 0, height)
	add := func(styled string) {
		if len(lines) < height {
			lines = append(lines, styled)
		}
	}

	if focus == focusNewSession {
		add("\x1b[1;36m" + padClipASCII(" NEW WORKER SESSION", width) + "\x1b[0m")
		add("\x1b[90m" + padClipASCII(" Pick a CLI (Enter):", width) + "\x1b[0m")
		for i, cli := range discovered {
			prefix := "  "
			if i == pickerIdx {
				prefix = "▸ "
				add("\x1b[7m" + padClipASCII(prefix+cli.Label, width) + "\x1b[0m")
			} else {
				add(padClipASCII(prefix+cli.Label, width))
			}
		}
		for len(lines) < height-1 {
			add(strings.Repeat(" ", width))
		}
		add("\x1b[90m" + padClipASCII(" j/k move · Esc back", width) + "\x1b[0m")
		return lines
	}

	add("\x1b[90m" + padClipASCII(" SESSIONS", width) + "\x1b[0m")
	for i, s := range sessions {
		st, _ := s.Status()
		glyph, color := statusGlyph(st)
		tree := " "
		if i > 0 {
			if i == len(sessions)-1 {
				tree = "└ "
			} else {
				tree = "├ "
			}
		}
		marker := " "
		if i == selected {
			marker = "▸"
		}
		raw := fmt.Sprintf("%s%s%s %s", marker, tree, glyph, s.Name)
		clipped := padClipASCII(raw, width)
		if i == selected && focus == focusSidebar {
			add("\x1b[7m" + clipped + "\x1b[0m")
		} else if i == selected {
			add("\x1b[1m" + color + clipped + "\x1b[0m")
		} else {
			add(color + clipped + "\x1b[0m")
		}
	}

	footerRows := 4
	for len(lines) < height-footerRows {
		add(strings.Repeat(" ", width))
	}
	if len(lines) < height {
		add("\x1b[90m" + strings.Repeat("─", width) + "\x1b[0m")
	}
	if len(lines) < height {
		ctxLine := " git: (none)"
		if branch != "" {
			ctxLine = " git: " + branch
		}
		add("\x1b[90m" + padClipASCII(ctxLine, width) + "\x1b[0m")
	}
	if len(lines) < height {
		if focus == focusSidebar {
			add("\x1b[36m" + padClipASCII(" j/k · n new · x close", width) + "\x1b[0m")
		} else {
			add("\x1b[90m" + padClipASCII(" ^G sidebar · ^Q quit", width) + "\x1b[0m")
		}
	}
	if len(lines) < height {
		if focus == focusSidebar {
			add("\x1b[36m" + padClipASCII(" Enter term · q quit", width) + "\x1b[0m")
		} else {
			add(strings.Repeat(" ", width))
		}
	}
	return lines
}

func statusGlyph(st string) (string, string) {
	switch st {
	case "working":
		return "●", "\x1b[36m"
	case "blocked":
		return "!", "\x1b[33m"
	case "done":
		return "✓", "\x1b[32m"
	case "error", "exited":
		return "×", "\x1b[31m"
	default:
		return "○", "\x1b[90m"
	}
}

func padClipASCII(s string, width int) string {
	if width <= 0 {
		return ""
	}
	var out strings.Builder
	w := 0
	for _, r := range s {
		rw := runeWidth(r)
		if w+rw > width {
			break
		}
		out.WriteRune(r)
		w += rw
	}
	if w < width {
		out.WriteString(strings.Repeat(" ", width-w))
	}
	return out.String()
}

func splitCommand(s string) []string {
	return strings.Fields(s)
}

func gitBranch(dir string) string {
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
