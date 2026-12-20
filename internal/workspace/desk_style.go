package workspace

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const deskReset = "\x1b[0m"

type deskRollup struct {
	needsYou int
	urgent   bool
	working  int
	ready    int
}

type deskAppearance struct {
	color   bool
	pending int
	rollup  deskRollup
	layout  *deskDetailLayout
}

func computeDeskRollup(st State, pending []row) deskRollup {
	r := deskRollup{needsYou: len(pending)}
	for _, item := range pending {
		if item.status == "needs_check" || item.status == "blocked" {
			r.urgent = true
			break
		}
	}
	for _, i := range st.Issues {
		for _, t := range i.Plan.Tickets {
			run := i.Runs[t.ID]
			switch {
			case i.Approved && (run.Status == "running" || run.Status == "reviewing"):
				r.working++
			case run.Status == "ready":
				r.ready++
			}
		}
		if i.Phase == "accepted" && len(i.Plan.Tickets) == 0 {
			r.ready++
		}
	}
	return r
}

func (a deskAppearance) rollupLine(width int) string {
	r := a.rollup
	if r.needsYou == 0 && r.working == 0 && r.ready == 0 {
		line := a.style("○", "90") + " idle"
		fit, _ := fitDeskLine(line, width-1)
		return fit
	}
	needsCode := "33"
	if r.urgent {
		needsCode = "31"
	}
	var wideParts, shortParts []string
	if r.needsYou > 0 {
		icon := a.style("◉", needsCode)
		wideParts = append(wideParts, fmt.Sprintf("%s %d needs you", icon, r.needsYou))
		shortParts = append(shortParts, fmt.Sprintf("%s%d", icon, r.needsYou))
	}
	if r.working > 0 {
		icon := a.style("◐", "36")
		wideParts = append(wideParts, fmt.Sprintf("%s %d working", icon, r.working))
		shortParts = append(shortParts, fmt.Sprintf("%s%d", icon, r.working))
	}
	if r.ready > 0 {
		icon := a.style("●", "32")
		wideParts = append(wideParts, fmt.Sprintf("%s %d ready", icon, r.ready))
		shortParts = append(shortParts, fmt.Sprintf("%s%d", icon, r.ready))
	}
	wide := strings.Join(wideParts, " · ")
	if fit, _ := fitDeskLine(wide, width-1); fit == wide {
		return wide
	}
	short := strings.Join(shortParts, " ")
	fit, _ := fitDeskLine(short, width-1)
	return fit
}

func (a deskAppearance) style(text, code string) string {
	if !a.color || code == "" || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + deskReset
}

func (a deskAppearance) tabs(page, width int) string {
	inbox := "Inbox"
	if a.pending != 0 {
		inbox = fmt.Sprintf("Inbox (%d)", a.pending)
	}
	format := func(labels []string, separator string) string {
		labels[3] = inbox
		labels[page] = a.style("["+labels[page]+"]", "1;36")
		return strings.Join(labels, separator)
	}
	wide := format(append([]string(nil), sections...), "  ")
	if fit, _ := fitDeskLine(wide, width-1); fit == wide {
		return wide
	}
	short := format([]string{"Chat", "Issues", "Agt", "Inbox", "Know", "Term"}, " ")
	if fit, _ := fitDeskLine(short, width-1); fit == short {
		return short
	}
	if page == 3 {
		return a.style(deskLine("["+inbox+"]", width), "1;36")
	}
	return a.style("["+sections[page]+"]", "1;36") + "  " + inbox
}

func (a deskAppearance) statusIcon(status string) string {
	switch status {
	case "needs_check", "blocked":
		return a.style("◉", "31")
	case "awaiting_approval", "awaiting_acceptance":
		return a.style("◉", "33")
	case "working", "running", "reviewing":
		return a.style("◐", "36")
	case "ready", "accepted":
		return a.style("●", "32")
	default:
		return a.style("○", "90")
	}
}

type deskDetail struct {
	text, patch string
}

// Only the currently open, immutable detail owns a cached layout.
// The live ledger, row labels, confirmation checks and terminal paints are unchanged.
type deskDetailLayout struct {
	source  deskDetail
	columns int
	color   bool
	rows    []string
}

func (d deskDetail) lines(columns int, a deskAppearance) []string {
	cache := a.layout
	if cache == nil {
		return d.layoutLines(columns, a)
	}
	if cache.rows != nil && cache.source == d && cache.columns == columns && cache.color == a.color {
		return cache.rows
	}
	*cache = deskDetailLayout{}
	rows := d.layoutLines(columns, a)
	if len(d.text)+len(d.patch) <= 1<<20 && len(rows) <= 32768 {
		*cache = deskDetailLayout{source: d, columns: columns, color: a.color, rows: rows}
	}
	return rows
}

func (d deskDetail) layoutLines(columns int, a deskAppearance) []string {
	lines := detailLines(d.text, columns)
	if d.patch == "" {
		return lines
	}
	inHunk := false
	for _, raw := range strings.Split(strings.ReplaceAll(d.patch, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(raw, "diff --git ") {
			inHunk = false
		} else if strings.HasPrefix(raw, "@@") {
			inHunk = true
		}
		style := deskDiffStyle(raw, inHunk)
		for _, line := range detailLines(raw, columns) {
			lines = append(lines, a.style(line, style))
		}
	}
	return lines
}

func deskDiffStyle(line string, inHunk bool) string {
	switch {
	case strings.HasPrefix(line, "diff --git "), !inHunk && (strings.HasPrefix(line, "+++ ") || strings.HasPrefix(line, "--- ")):
		return "1"
	case strings.HasPrefix(line, "@@"):
		return "36"
	case strings.HasPrefix(line, "+"):
		return "32"
	case strings.HasPrefix(line, "-"):
		return "31"
	default:
		return ""
	}
}

func deskPlanText(i Issue) string {
	var text strings.Builder
	fmt.Fprintf(&text, "%s\n\nGoal: %s\nBase: %s\n\nTickets", i.Digest, i.Plan.Goal, i.Plan.Base)
	for _, t := range i.Plan.Tickets {
		fmt.Fprintf(&text, "\n\n%s · %s\n%s\n  Agent: %s\n  Write: %s\n  Depends: %s\n  Checks: %s",
			t.ID, t.Title, t.Brief, t.Agent, deskPlanPaths(t.Write), deskPlanList(t.Depends), deskPlanList(t.Checks))
		if len(t.Read) != 0 {
			fmt.Fprintf(&text, "\n  Read: %s", deskPlanPaths(t.Read))
		}
		if len(t.Knowledge) != 0 {
			fmt.Fprintf(&text, "\n  Knowledge: %s", deskPlanPaths(t.Knowledge))
		}
	}
	return text.String()
}

func deskPlanPaths(paths []string) string {
	quoted := make([]string, len(paths))
	for i, path := range paths {
		quoted[i] = strconv.Quote(path)
	}
	return deskPlanList(quoted)
}

func deskPlanList(values []string) string {
	if len(values) == 0 {
		return "—"
	}
	return strings.Join(values, ", ")
}

func deskAttemptText(a Attempt) string {
	lines := []string{fmt.Sprintf("Attempt %d", a.Number)}
	add := func(label, value string) {
		if value != "" {
			lines = append(lines, label+": "+value)
		}
	}
	add("Candidate", a.Candidate)
	add("Worker session", a.Worker)
	if a.Review != nil {
		add("Review", a.Review.Verdict)
		add("Reason", a.Review.Reason)
		add("Review digest", a.Review.Digest)
		add("Review session", a.Review.Session)
	}
	add("Notes", a.Notes)
	if !a.Started.IsZero() {
		add("Started", a.Started.Format(time.RFC3339Nano))
	}
	if !a.Received.IsZero() {
		add("Received", a.Received.Format(time.RFC3339Nano))
	}
	return strings.Join(lines, "\n")
}
