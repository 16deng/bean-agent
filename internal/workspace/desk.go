package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"
	"golang.org/x/text/width"
)

var sections = []string{"Discussion", "Issues", "Agents", "Inbox", "Knowledge", "Terminal"}

type row struct {
	label, detail string
	load          func() string
}

func (s Store) desk(parent context.Context, input, out *os.File) error {
	if !term.IsTerminal(int(input.Fd())) || !term.IsTerminal(int(out.Fd())) {
		return fmt.Errorf("the workbench requires a terminal; use status for JSON")
	}
	ctx, cancel := context.WithCancel(parent)
	runner := make(chan error, 1)
	go func() { runner <- s.run(ctx, false) }()
	defer cancel()
	fd := int(input.Fd())
	mode, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, mode)
	fmt.Fprint(out, "\x1b[?1049h")
	defer fmt.Fprint(out, "\x1b[?1049l")
	ticks := time.NewTicker(500 * time.Millisecond)
	defer ticks.Stop()
	key := make(chan byte, 1)
	keys := func() {
		go func() {
			var one [1]byte
			if _, err := io.ReadFull(input, one[:]); err != nil {
				close(key)
			} else {
				key <- one[0]
			}
		}()
	}
	keys()
	page, selected, escape, offset := 0, 0, 0, 0
	last, detail, notice := "", "", ""
	for {
		state, readErr := s.read()
		if readErr != nil {
			return readErr
		}
		issue, _ := state.current()
		items := s.rows(state, issue, page)
		if selected >= len(items) && len(items) != 0 {
			selected = len(items) - 1
		}
		columns, height, _ := term.GetSize(int(out.Fd()))
		screen := renderDesk(state, issue, items, columns, height, page, selected, offset, detail, notice)
		if screen != last {
			fmt.Fprint(out, "\x1b[H\x1b[2J", strings.ReplaceAll(screen, "\n", "\r\n"))
			last = screen
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-runner:
			if err != nil {
				notice = err.Error()
			}
		case <-ticks.C:
		case ch, ok := <-key:
			if !ok || ch == 3 || ch == 4 {
				return nil
			}
			if ch == 27 {
				escape = 1
			} else if escape == 1 && ch == '[' {
				escape = 2
			} else if escape == 2 {
				if ch == 'A' || ch == 'B' {
					delta := -1
					if ch == 'B' {
						delta = 1
					}
					if detail != "" {
						offset = max(0, min(len(detailLines(detail, max(12, columns)-1))-1, offset+delta))
					} else {
						selected = max(0, min(len(items)-1, selected+delta))
					}
				}
				escape = 0
			} else {
				escape = 0
				switch ch {
				case 'q':
					if detail == "" {
						return nil
					}
					detail, offset = "", 0
				case '\t':
					page, selected, detail, offset = (page+1)%len(sections), 0, "", 0
				case '\r', '\n':
					switch {
					case page == 0 && selected == 0 && detail == "":
						term.Restore(fd, mode)
						notice = s.prompt(ctx, input, out)
						if _, err = term.MakeRaw(fd); err != nil {
							return err
						}
						last = ""
					case page == 5 && detail == "":
						term.Restore(fd, mode)
						cmd := exec.CommandContext(ctx, "/bin/sh", "-i")
						cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = state.Repository, input, out, out
						if err = cmd.Run(); err != nil {
							notice = err.Error()
						}
						if _, err = term.MakeRaw(fd); err != nil {
							return err
						}
						last = ""
					case len(items) != 0 && detail == "":
						detail, offset = items[selected].detail, 0
						if items[selected].load != nil {
							detail = items[selected].load()
						}
					}
				}
			}
			keys()
		}
	}
}

func (s Store) prompt(ctx context.Context, input, out *os.File) string {
	fmt.Fprint(out, "\x1b[H\x1b[2JDiscussion\nType a message or use /plan TEXT, /approve SHA256, /accept ISSUE SHA256\n\n> ")
	line, err := bufio.NewReader(input).ReadString('\n')
	if err != nil {
		return ""
	}
	line = strings.TrimSpace(line)
	head, rest, _ := strings.Cut(line, " ")
	switch head {
	case "/approve":
		err = s.approve(ctx, strings.TrimSpace(rest))
	case "/accept":
		fields := strings.Fields(rest)
		if len(fields) != 2 {
			return "Use /accept ISSUE SHA256"
		}
		var issue int
		issue, err = positive(fields[0])
		if err == nil {
			err = s.accept(issue, fields[1])
		}
	case "/plan":
		_, err = s.discuss(ctx, rest, true)
	case "/comment":
		number, parts, ok := strings.Cut(rest, " ")
		task, message, hasMessage := strings.Cut(parts, " ")
		if !ok || !hasMessage {
			return "Use /comment ISSUE TASK|- MESSAGE"
		}
		var issue int
		issue, err = positive(number)
		if err == nil {
			if task == "-" {
				task = ""
			}
			err = s.comment(issue, task, message)
		}
	case "/retry":
		task, evidence, _ := strings.Cut(rest, " ")
		err = s.retry(task, evidence)
	case "/main":
		err = s.switchMain(strings.TrimSpace(rest))
	case "":
		return ""
	default:
		_, err = s.discuss(ctx, line, false)
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func (s Store) rows(st State, issue *Issue, page int) []row {
	var items []row
	switch page {
	case 0:
		items = append(items, row{label: "Talk to " + st.Config.Main})
		for n := len(st.Discussion) - 1; n >= 0; n-- {
			d := st.Discussion[n]
			items = append(items, row{label: d.Role + "  " + strings.SplitN(d.Text, "\n", 2)[0], detail: d.Text})
		}
	case 1:
		for n := len(st.Issues) - 1; n >= 0; n-- {
			i := st.Issues[n]
			items = append(items, row{label: fmt.Sprintf("#%d  %s  %s", i.Number, i.Phase, i.Plan.Goal),
				load: func() string {
					data, _ := json.MarshalIndent(i, "", "  ")
					return "Plan " + i.Digest + "\n\n" + string(data)
				}})
			for _, t := range i.Plan.Tickets {
				run := i.Runs[t.ID]
				if !i.Approved {
					run.Status = "awaiting_approval"
				}
				reason := run.Reason
				if run.Status == "queued" {
					for _, dep := range t.Depends {
						if i.Runs[dep].Status != "ready" {
							reason += " Waiting for " + dep
						}
					}
				}
				label := fmt.Sprintf("  %s  %s  %s", t.ID, t.Agent, run.Status)
				attempts, _ := json.MarshalIndent(run.Attempts, "", "  ")
				items = append(items, row{label: label + "  " + reason, detail: t.Title + "\n" + t.Brief + "\n\n" + reason + "\n\n" + string(attempts)})
			}
		}
	case 2:
		for _, name := range sortedKeys(st.Config.Agents) {
			a := st.Config.Agents[name]
			items = append(items, row{label: strings.TrimSpace(name + "  " + a.Kind + "  " + a.Model), detail: agentSessions(issue, name)})
		}
	case 3:
		return s.inboxRows(st)
	case 4:
		for _, name := range st.Config.Knowledge {
			items = append(items, row{label: name, load: func() string {
				base := ""
				if issue != nil {
					base = issue.Plan.Base
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if base == "" {
					base, _ = head(ctx, st.Repository)
				}
				body, err := committed(ctx, st.Repository, base, name)
				if err != nil {
					return err.Error()
				}
				return body
			}})
		}
	case 5:
		items = append(items, row{label: "Open project shell"})
	}
	return items
}

func (s Store) inboxRows(st State) []row {
	var pending, history []row
	for n := len(st.Issues) - 1; n >= 0; n-- {
		i := st.Issues[n]
		current := n == len(st.Issues)-1
		if current && !i.Approved && i.Phase == "draft" {
			pending = append(pending, row{
				label: fmt.Sprintf("Review plan  #%d  %s", i.Number, i.Plan.Goal),
				load: func() string {
					plan, _ := json.MarshalIndent(i.Plan, "", "  ")
					return fmt.Sprintf("Plan #%d awaiting approval\n%s\n\n%s", i.Number, i.Digest, plan)
				},
			})
		}
		if i.Final != "" {
			final := s.deliveryRow(i, "integration", 1, i.Final)
			switch {
			case i.Phase == "awaiting_acceptance" && !i.Accepted:
				final.label = "Accept delivery  " + final.label
				pending = append(pending, final)
			case current && i.Phase == "blocked":
				final.label = fmt.Sprintf("Check integration  #%d  %s", i.Number, i.Reason)
				pending = append(pending, final)
			default:
				history = append(history, final)
			}
		} else if current && i.Phase == "needs_check" {
			reason := fmt.Sprintf("Check integration  #%d / 1  %s", i.Number, i.Reason)
			pending = append(pending, row{label: reason, detail: reason})
		}
		for _, t := range i.Plan.Tickets {
			run := i.Runs[t.ID]
			if current && i.Phase == "working" && (run.Status == "needs_check" || run.Status == "blocked") && len(run.Attempts) > 0 {
				attempt := run.Attempts[len(run.Attempts)-1]
				title := fmt.Sprintf("Check attempt  #%d  %s / %d", i.Number, t.ID, attempt.Number)
				pending = append(pending, row{label: title + "  " + run.Reason, load: func() string {
					record, _ := json.MarshalIndent(attempt, "", "  ")
					return title + "\n" + t.Title + "\n" + run.Reason + "\n\n" + string(record)
				}})
			}
			for _, a := range run.Attempts {
				if a.Candidate != "" {
					history = append(history, s.deliveryRow(i, t.ID, a.Number, a.Candidate))
				}
			}
		}
	}
	return append(pending, history...)
}

func agentSessions(issue *Issue, name string) string {
	if issue == nil {
		return ""
	}
	var lines []string
	if issue.Plan.Config.Main == name && issue.Planner != "" {
		lines = append(lines, "Planning  "+issue.Planner)
	}
	if issue.Plan.Config.Main == name && issue.SummarySession != "" {
		lines = append(lines, "Delivery summary  "+issue.SummarySession)
	}
	for _, t := range issue.Plan.Tickets {
		for _, a := range issue.Runs[t.ID].Attempts {
			if t.Agent == name && a.Worker != "" {
				lines = append(lines, fmt.Sprintf("%s / %d  worker  %s", t.ID, a.Number, a.Worker))
			}
			if issue.Plan.Config.Reviewer == name && a.Review != nil {
				lines = append(lines, fmt.Sprintf("%s / %d  review  %s", t.ID, a.Number, a.Review.Session))
			}
		}
	}
	return strings.Join(lines, "\n")
}

func (s Store) deliveryRow(i Issue, task string, attempt int, sha string) row {
	return row{label: fmt.Sprintf("#%d  %s / %d  %.12s", i.Number, task, attempt, sha), load: func() string {
		c, err := s.candidate(&i, task, attempt, sha)
		if err != nil {
			return err.Error()
		}
		reports, _ := json.MarshalIndent(c.Tests, "", "  ")
		detail := sha + "\n"
		if task == "integration" && i.Summary != "" {
			detail += "\n" + i.Summary + "\n"
		}
		return detail + "\n" + string(reports) + "\n\n" + string(c.Patch)
	}}
}

func renderDesk(st State, issue *Issue, rows []row, width, height, page, selected, offset int, detail, notice string) string {
	width, height = max(12, width), max(8, height)
	title := "BeanAgent  ·  " + filepath.Base(st.Repository)
	if issue != nil {
		title += fmt.Sprintf("  ·  #%d %s", issue.Number, issue.Phase)
	}
	header := strings.Join(sections, "  ")
	if utf8.RuneCountInString(header) >= width {
		header = fmt.Sprintf("%s  (%d/%d)", sections[page], page+1, len(sections))
	}
	lines := []string{title, header, sections[page]}
	size := height - 5
	if detail != "" {
		content := detailLines(detail, width-1)
		offset := min(offset, len(content)-1)
		lines = append(lines, content[offset:min(len(content), offset+size)]...)
	} else {
		start := max(0, selected-size+1)
		for n := start; n < min(len(rows), start+size); n++ {
			prefix := "  "
			if n == selected {
				prefix = "› "
			}
			lines = append(lines, prefix+rows[n].label)
		}
	}
	if notice != "" {
		lines = append(lines, notice)
	}
	lines = append(lines, "↑↓ Navigate  Enter Open  Tab Switch  q Back")
	for n, line := range lines {
		display := detailLines(line, width-1)
		lines[n] = display[0]
		if len(display) > 1 {
			lines[n] = detailLines(line, width-2)[0] + "…"
		}
	}
	return strings.Join(lines, "\n")
}

func detailLines(value string, columns int) []string {
	var lines []string
	var line strings.Builder
	used := 0
	for _, r := range value {
		if r == '\n' {
			lines = append(lines, line.String())
			line.Reset()
			used = 0
			continue
		}
		// Project files and model replies never control the terminal.
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			r = ' '
		}
		cell := 1
		switch width.LookupRune(r).Kind() {
		case width.EastAsianWide, width.EastAsianFullwidth:
			cell = 2
		}
		if used+cell > columns {
			lines = append(lines, line.String())
			line.Reset()
			used = 0
		}
		line.WriteRune(r)
		used += cell
	}
	return append(lines, line.String())
}
