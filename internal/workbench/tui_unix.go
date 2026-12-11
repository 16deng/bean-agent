//go:build linux || darwin

package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"unicode"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
	"golang.org/x/text/width"
)

const ledger = "/v1/threads/ledger"
const deliveries = ledger + "/deliveries"

const (
	discussion = iota
	issues
	detail
	sessions
	results
	files
)

var titles = [...]string{"Project/Main discussion", "Issues", "Issue details", "Sessions/terminal", "Results inbox", "Project files"}

type screen struct {
	view, offset, selected int
	text                   string
	rows                   []domain.Delivery
	preview                bool
	loading                bool
	problem                string
}

// TUI exposes only authenticated read routes. It owns the foreground terminal
// until it returns; neither response text nor key input is executed.
func TUI(c client.Client) (err error) {
	for _, f := range []*os.File{os.Stdin, os.Stdout} {
		fd := int(f.Fd())
		group, e := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		if e != nil || group != unix.Getpgrp() || !term.IsTerminal(fd) {
			return errors.New("bean tui requires a foreground terminal")
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGTSTP)
	defer stop()
	resize := make(chan os.Signal, 1)
	signal.Notify(resize, syscall.SIGWINCH)
	defer signal.Stop(resize)
	// Read cancellation keys during startup, but do not draw or switch
	// screens until both initial reads have succeeded.
	var s screen
	initial := true
	alternate := false
	fd := int(os.Stdin.Fd())
	old, e := term.MakeRaw(fd)
	if e != nil {
		return e
	}
	defer func() {
		err = errors.Join(err, term.Restore(fd, old))
		if alternate {
			_, e := io.WriteString(os.Stdout, "\x1b[?1049l")
			err = errors.Join(err, e)
		}
	}()

	type input struct {
		key byte
		err error
	}
	keys := make(chan input)
	// A single blocking reader, with no polling. If a signal arrives while
	// Read is blocked, returning restores the TTY and the CLI process exits.
	go func() {
		var buf [1]byte
		for {
			_, e := io.ReadFull(os.Stdin, buf[:])
			select {
			case keys <- input{buf[0], e}:
			case <-ctx.Done():
				return
			}
			if e != nil {
				return
			}
		}
	}()
	var history []screen
	var current <-chan screen
	var cancelCurrent context.CancelFunc
	abandon := func() {
		if cancelCurrent != nil {
			cancelCurrent()
		}
		cancelCurrent, current = nil, nil
	}
	defer abandon()
	start := func(next screen, fetch func(context.Context, screen) screen) {
		abandon()
		requestCtx, cancel := context.WithCancel(ctx)
		done := make(chan screen, 1)
		cancelCurrent, current = cancel, done
		s = next
		s.loading = true
		// Only the loop owns s and history. A private, buffered result
		// channel lets an abandoned worker finish without a receiver.
		go func() {
			done <- fetch(requestCtx, next)
		}()
	}
	change := func(view int) {
		start(screen{view: view}, func(ctx context.Context, _ screen) screen {
			next, e := load(ctx, c, view)
			if e != nil {
				next.problem = "Could not load this view. Press r to retry."
			}
			return next
		})
	}
	open := func(parent screen) {
		if len(parent.rows) == 0 {
			return
		}
		d := parent.rows[parent.selected]
		next := screen{view: detail}
		isIssueView := parent.view == issues || parent.view == detail
		if !isIssueView {
			next.view, next.preview = parent.view, true
		}
		start(next, func(ctx context.Context, next screen) screen {
			v, e := inspect(ctx, c, d.Run)
			switch {
			case e != nil || v.Issue != d.Issue || v.Revision != d.Revision:
				next.problem = "The selected delivery could not be confirmed."
			case isIssueView:
				next.text = issueText(v)
			default:
				next.text, next.problem = fileText(d, v)
			}
			return next
		})
	}
	change(discussion)
	escape := byte(0)
	for ctx.Err() == nil {
		if !initial {
			if e := draw(&s); e != nil {
				return e
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-resize:
			continue
		case next := <-current:
			abandon()
			if ctx.Err() != nil {
				return nil
			}
			if initial {
				if next.problem != "" {
					return errors.New("cannot open ledger discussion; check the service and use an owner or main token")
				}
				alternate = true
				if _, e := io.WriteString(os.Stdout, "\x1b[?1049h"); e != nil {
					return e
				}
				initial = false
			}
			s = next
		case in := <-keys:
			if in.err != nil {
				if errors.Is(in.err, io.EOF) {
					return nil
				}
				return in.err
			}
			key := in.key
			if key == 3 || key == 4 || key == 26 {
				return nil
			}
			// Do not interpret the trailing bytes of common terminal key
			// sequences as single-key navigation commands.
			if key == 27 {
				escape = 1
				continue
			}
			if escape != 0 {
				if escape == 1 && (key == '[' || key == 'O') {
					escape = 2
					continue
				}
				if escape == 1 || (key >= 0x40 && key <= 0x7e) {
					escape = 0
				}
				continue
			}
			if key == 'q' {
				return nil
			}
			if initial {
				continue
			}
			switch key {
			case 'b', 127, 8:
				if len(history) != 0 {
					abandon()
					s = history[len(history)-1]
					history = history[:len(history)-1]
				} else if s.view != discussion {
					change(discussion)
				}
			case '1', '2', '3', '4', '5', '6':
				history = nil
				change(int(key - '1'))
			case 'r':
				if len(history) != 0 {
					open(history[len(history)-1])
				} else {
					change(s.view)
				}
			case 'j', 'k':
				delta := 1
				if key == 'k' {
					delta = -1
				}
				if len(s.rows) != 0 {
					s.selected = max(0, min(s.selected+delta, len(s.rows)-1))
				} else {
					s.offset = max(0, s.offset+delta)
				}
			case '\r', '\n':
				if len(s.rows) != 0 {
					history = append(history, s)
					open(s)
				}
			}
		}
	}
	return nil
}

func get(ctx context.Context, c client.Client, path string, dst any) error {
	return c.Value(ctx, "GET", path, nil, dst)
}

func inspect(ctx context.Context, c client.Client, run int) (domain.Inspection, error) {
	var v domain.Inspection
	if run < 1 || run > 2147483647 {
		return v, domain.Invalid
	}
	e := get(ctx, c, fmt.Sprintf("%s/%d", deliveries, run), &v)
	if e == nil && (v.Thread != domain.Thread || v.Run != run || v.Issue < 1 || v.Revision < 1) {
		e = domain.BadArtifact
	}
	return v, e
}

func load(ctx context.Context, c client.Client, view int) (screen, error) {
	s := screen{view: view}
	var text strings.Builder
	switch view {
	case discussion:
		var status, comments json.RawMessage
		if e := get(ctx, c, ledger, &status); e != nil {
			return s, e
		}
		if e := get(ctx, c, ledger+"/comments", &comments); e != nil {
			return s, e
		}
		// These endpoints have no shared response type in the supplied API.
		// Preserve their actual fields instead of guessing a comment schema.
		fmt.Fprintln(&text, "Current project · ledger thread\n\nThread status")
		text.WriteString(pretty(status))
		fmt.Fprintln(&text, "\n\nComments")
		text.WriteString(pretty(comments))
	case sessions:
		var list domain.NativeSessionList
		if e := get(ctx, c, ledger+"/native-sessions", &list); e != nil {
			return s, e
		}
		if list.ThreadID != domain.Thread {
			return s, domain.BadArtifact
		}
		fmt.Fprintln(&text, "Recorded terminal receipts only.")
		if len(list.Sessions) == 0 {
			fmt.Fprintln(&text, "No receipts.")
		}
		for _, n := range list.Sessions {
			fmt.Fprintf(&text, "\n%s · PID %d\nLaunch %s\nReady receipt: %v\n", n.CLI, n.PID, n.LaunchID, n.ReadyAt)
			if n.ExitedAt == nil {
				fmt.Fprintln(&text, "No exit receipt (not a live check).")
			} else {
				fmt.Fprintf(&text, "Exit receipt: %v\n", *n.ExitedAt)
			}
			if n.ExitCode != nil {
				fmt.Fprintf(&text, "Exit code: %d\n", *n.ExitCode)
			}
		}
	case detail:
		// The entry is also an authorized index, so it never invents an
		// Issue or silently selects a different Run.
		fallthrough
	case issues, results, files:
		var inbox struct {
			Thread string `json:"thread_id"`
			Runs   []int  `json:"run_ids"`
		}
		if e := get(ctx, c, deliveries, &inbox); e != nil {
			return s, e
		}
		if inbox.Thread != domain.Thread {
			return s, domain.BadArtifact
		}
		for _, id := range inbox.Runs {
			v, e := inspect(ctx, c, id)
			if e != nil {
				// Do not retain a partial list on failure.
				return screen{view: view}, e
			}
			if view == results && !domain.ValidDigest(v.OutputHash) {
				continue
			}
			if view == files && (!domain.ValidDigest(v.OutputHash) || !knownPath(v.Delivery)) {
				continue
			}
			s.rows = append(s.rows, v.Delivery)
		}
		if len(s.rows) == 0 {
			switch view {
			case results:
				text.WriteString("No completed deliveries in this inbox.")
			case files:
				text.WriteString("No inspected delivery paths in this project.")
			default:
				text.WriteString("No issues in the delivery index.")
			}
		}
	}
	s.text = text.String()
	return s, nil
}

func pretty(raw json.RawMessage) string {
	b, e := json.MarshalIndent(raw, "", "  ")
	if e != nil {
		return "Response could not be displayed."
	}
	return string(b)
}

func issueText(v domain.Inspection) string {
	spec, _ := json.Marshal(v.Spec)
	return fmt.Sprintf("Issue %d\nIssue status: %s\nRun %d\nRun status: %s\nRevision %d\nAttempt: %s\nWrite status: %s\nInput SHA-256: %s\nResult SHA-256: %s\nAccepted by: %s\nAccepted SHA-256: %s\n\nPlan specification\n%s", v.Issue, v.IssueState, v.Run, v.RunState, v.Revision, v.Attempt, v.WriteState, v.InputHash, v.OutputHash, v.AcceptedBy, v.AcceptedHash, pretty(spec))
}

func knownPath(d domain.Delivery) bool {
	return d.ActualPath == domain.Report || d.ActualPath == domain.VersionFile(d.Run) || d.ActualPath == domain.CodingFile(d.Run)
}

func fileText(d domain.Delivery, v domain.Inspection) (string, string) {
	if v.Run != d.Run || v.Issue != d.Issue || v.Revision != d.Revision || v.Attempt != d.Attempt ||
		v.InputHash != d.InputHash || v.OutputHash != d.OutputHash || v.ActualPath != d.ActualPath ||
		!domain.ValidDigest(d.InputHash) || !domain.ValidDigest(d.OutputHash) || !knownPath(d) ||
		len(v.File) == 0 || domain.Hash(v.File) != d.OutputHash {
		return "", "No verified file for this selection."
	}
	return fmt.Sprintf("%s\nIssue %d · Run %d · Revision %d\nAttempt: %s\nInput SHA-256: %s\nFile SHA-256: %s\n\n%s", d.ActualPath, d.Issue, d.Run, d.Revision, d.Attempt, d.InputHash, d.OutputHash, v.File), ""
}

// Render ASCII and printable wide letters with their terminal cell widths.
// Escape controls, format marks and runes with ambiguous cell widths.
func wrap(s string, columns int) []string {
	var lines []string
	var row strings.Builder
	cells := 0
	flush := func() {
		lines = append(lines, row.String())
		row.Reset()
		cells = 0
	}
	for _, r := range s {
		if r == '\n' {
			flush()
			continue
		}
		kind := width.LookupRune(r).Kind()
		if unicode.IsPrint(r) && (kind == width.EastAsianWide || kind == width.EastAsianFullwidth) && columns >= 2 {
			if cells+2 > columns {
				flush()
			}
			row.WriteRune(r)
			cells += 2
			continue
		}
		piece := string(r)
		if r < ' ' || r > '~' {
			piece = fmt.Sprintf("\\u{%04X}", r)
		}
		for i := range len(piece) {
			if cells == columns {
				flush()
			}
			row.WriteByte(piece[i])
			cells++
		}
	}
	flush()
	return lines
}

func draw(s *screen) error {
	w, h, e := term.GetSize(int(os.Stdout.Fd()))
	if e != nil {
		return e
	}
	if w < 2 || h < 2 {
		_, e := io.WriteString(os.Stdout, "\x1b[H\x1b[2J")
		return e
	}
	w = min(w-1, 240) // Leave the last cell unused to avoid autowrap.
	h = min(h, 200)
	header := wrap(titles[s.view]+" | read only", w)
	if s.preview {
		header = append(header, wrap("Verified file preview", w)...)
	}
	footer := wrap("1 Project | 2 Issues | 3 Detail\n4 Sessions | 5 Results | 6 Files\nj/k Move | Enter Open\nb Back | r Refresh | q Quit", w)
	header = header[:min(len(header), h-1)]
	footer = footer[:min(len(footer), max(0, h-len(header)-1))]
	room := h - len(header) - len(footer)
	var body []string
	if s.loading {
		body = wrap("Loading...", w)
	} else if len(s.rows) != 0 {
		// Keep the selected index visible, even with wrapped IDs or paths.
		for i := s.selected; i < len(s.rows) && len(body) < room; i++ {
			d := s.rows[i]
			mark := " "
			if i == s.selected {
				mark = ">"
			}
			label := fmt.Sprintf("%s%d/%d Issue %d Run %d\n  %s / %s", mark, i+1, len(s.rows), d.Issue, d.Run, d.IssueState, d.RunState)
			if s.view == files {
				label += "\n  " + d.ActualPath
			} else if s.view == results {
				label += "\n  SHA-256: " + d.OutputHash
			}
			body = append(body, wrap(label, w)...)
		}
	} else {
		text := s.text
		if s.problem != "" {
			text = s.problem
		}
		body = wrap(text, w)
		s.offset = min(s.offset, max(0, len(body)-room))
		body = body[s.offset:]
	}
	body = body[:min(room, len(body))]
	var frame strings.Builder
	frame.WriteString("\x1b[H\x1b[2J")
	for i, line := range header {
		fmt.Fprintf(&frame, "\x1b[%d;1H%s", i+1, line)
	}
	for i, line := range body {
		fmt.Fprintf(&frame, "\x1b[%d;1H%s", len(header)+i+1, line)
	}
	for i, line := range footer {
		fmt.Fprintf(&frame, "\x1b[%d;1H%s", h-len(footer)+i+1, line)
	}
	_, e = io.WriteString(os.Stdout, frame.String())
	return e
}
