package workspace

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/adapter/codex"
	"golang.org/x/term"
)

const inboxPage = 3

const (
	deskMouseEnable  = "\x1b[?1000h\x1b[?1006h"
	deskMouseDisable = "\x1b[?1006l\x1b[?1000l"
)

var sections = []string{"Discussion", "Issues", "Agents", "Inbox", "Knowledge", "Terminal"}

type deskMenuKind uint8

const (
	menuPage deskMenuKind = iota
	menuToggleSidebar
	menuToggleMouse
	menuSwitchMain
	menuPickModelAgent
	menuSelectModel
	menuShowHelp
	menuBackToRoot
)

type deskMenuEntry struct {
	label string
	kind  deskMenuKind
	page  int
	agent string
	model string
}

func buildDeskMenuEntries(st State, wide, conversationsHidden, mouseEnabled bool) []deskMenuEntry {
	entries := []deskMenuEntry{
		{label: "Main conversation", kind: menuPage, page: 0},
		{label: "Issues", kind: menuPage, page: 1},
		{label: "Agents", kind: menuPage, page: 2},
		{label: "Inbox", kind: menuPage, page: 3},
		{label: "Knowledge", kind: menuPage, page: 4},
		{label: "Terminal", kind: menuPage, page: 5},
	}
	if wide {
		label := "Hide conversations"
		if conversationsHidden {
			label = "Show conversations"
		}
		entries = append(entries, deskMenuEntry{label: label, kind: menuToggleSidebar, page: deskToggleConversations})
	}
	mouseLabel := "Mouse: On (disable)"
	if !mouseEnabled {
		mouseLabel = "Mouse: Off (enable)"
	}
	entries = append(entries, deskMenuEntry{label: mouseLabel, kind: menuToggleMouse})
	for _, name := range sortedKeys(st.Config.Agents) {
		label := "Use main: " + name
		if name == st.Config.Main {
			label += " (current)"
		}
		entries = append(entries, deskMenuEntry{label: label, kind: menuSwitchMain, agent: name})
	}
	for _, name := range sortedKeys(st.Config.Agents) {
		agent := st.Config.Agents[name]
		label := "Select model: " + name
		if agent.Model != "" {
			label += " (" + agent.Model + ")"
		}
		entries = append(entries, deskMenuEntry{label: label, kind: menuPickModelAgent, agent: name})
	}
	entries = append(entries, deskMenuEntry{label: "Keyboard shortcuts", kind: menuShowHelp})
	return entries
}

func filterDeskMenuEntries(entries []deskMenuEntry, filter string) []deskMenuEntry {
	q := strings.ToLower(strings.TrimSpace(filter))
	if q == "" {
		return entries
	}
	var out []deskMenuEntry
	for _, e := range entries {
		if strings.Contains(strings.ToLower(e.label), q) {
			out = append(out, e)
		}
	}
	return out
}

func parseModelCatalog(catalog string) []string {
	seen := make(map[string]bool)
	var models []string
	for _, line := range strings.Split(strings.ReplaceAll(catalog, "\r\n", "\n"), "\n") {
		if strings.IndexFunc(line, func(r rune) bool { return unicode.IsControl(r) && r != '\t' }) >= 0 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		candidate := strings.Trim(fields[0], ",;:")
		if candidate == "" || !validModel(candidate) || seen[candidate] {
			continue
		}
		seen[candidate] = true
		models = append(models, candidate)
	}
	return models
}

func deskHelpText() string {
	return strings.Join([]string{
		"Keyboard & Mouse Shortcuts",
		"",
		"Global:",
		"  Ctrl+P       Open command palette (filter, switch view/main/model, toggle mouse)",
		"  Tab          Switch to next section",
		"  Ctrl+C/D     Quit workbench",
		"",
		"Navigation & Details:",
		"  ↑ / ↓        Move selection or scroll detail / diff",
		"  Enter        Open selected item or shell",
		"  q            Close detail / back",
		"  a / y / n    Approve plan or accept delivery confirmation",
		"",
		"Composer:",
		"  Enter        Send main discussion message / save issue note",
		"  Ctrl+S       Deliver issue note to active agent",
		"  Ctrl+J       Insert newline",
		"  Ctrl+G       Leave composer to browse",
		"",
		"Mouse (disable with BEAN_NO_MOUSE=1 or Ctrl+P):",
		"  Left click   Switch tab, select sidebar item, or open list row",
		"  Wheel ↑ / ↓  Scroll detail, diff, discussion, or list",
	}, "\n")
}

func deskTabHit(a deskAppearance, page, width, col int) (int, bool) {
	if col < 1 {
		return 0, false
	}
	inbox := "Inbox"
	if a.pending != 0 {
		inbox = fmt.Sprintf("Inbox (%d)", a.pending)
	}
	matchLabels := func(labels []string, sep string) (int, bool) {
		labels[3] = inbox
		pos := 1
		sepWidth := len(sep)
		for i, label := range labels {
			text := label
			if i == page {
				text = "[" + text + "]"
			}
			_, cells := fitDeskLine(text, width)
			if col >= pos && col < pos+cells {
				return i, true
			}
			pos += cells + sepWidth
		}
		return 0, false
	}
	wideLabels := append([]string(nil), sections...)
	wideLabels[3] = inbox
	wideLabels[page] = "[" + wideLabels[page] + "]"
	wide := strings.Join(wideLabels, "  ")
	if fit, _ := fitDeskLine(wide, width-1); fit == wide {
		return matchLabels(append([]string(nil), sections...), "  ")
	}
	shortBase := []string{"Chat", "Issues", "Agt", "Inbox", "Know", "Term"}
	shortLabels := append([]string(nil), shortBase...)
	shortLabels[3] = inbox
	shortLabels[page] = "[" + shortLabels[page] + "]"
	short := strings.Join(shortLabels, " ")
	if fit, _ := fitDeskLine(short, width-1); fit == short {
		return matchLabels(shortBase, " ")
	}
	if page != inboxPage {
		_, activeCells := fitDeskLine("["+sections[page]+"]", width)
		_, inboxCells := fitDeskLine(inbox, width)
		if col >= 1 && col <= activeCells {
			return page, true
		}
		if col >= activeCells+3 && col < activeCells+3+inboxCells {
			return inboxPage, true
		}
	}
	return 0, false
}

func deskListClickIndex(clickRow, selected, total, height, replyLines int) (int, bool) {
	if total <= 0 {
		return 0, false
	}
	size := max(1, max(8, height)-5-replyLines)
	rowOffset := clickRow - 4
	if rowOffset < 0 || rowOffset >= size {
		return 0, false
	}
	start := max(0, selected-size+1)
	idx := start + rowOffset
	if idx < 0 || idx >= total {
		return 0, false
	}
	return idx, true
}

func deskSidebarHit(issues []Issue, active *Issue, height, clickRow int) (targetPage int, issueNumber int, openMenu bool, ok bool) {
	if clickRow < 2 {
		return 0, 0, false, false
	}
	if clickRow == 2 {
		return 0, 0, false, true
	}
	rowIdx := 3
	if active != nil {
		if clickRow == rowIdx {
			return 1, active.Number, false, true
		}
		rowIdx++
	}
	for index := len(issues) - 1; index >= 0 && rowIdx-1 < height-2; index-- {
		issue := &issues[index]
		if active == nil || issue.Number != active.Number {
			if clickRow == rowIdx {
				return 1, issue.Number, false, true
			}
			rowIdx++
		}
	}
	if clickRow == rowIdx {
		return inboxPage, 0, false, true
	}
	if clickRow == rowIdx+1 {
		return 0, 0, true, true
	}
	return 0, 0, false, false
}

const discussionReplyPendingNotice = "Wait for the current reply before sending."
const nothingNeedsAttentionNotice = "Nothing needs attention"

type deskReturnState struct {
	page          int
	selected      int
	offset        int
	selectedIssue int
	discussion    *issueDiscussionView
	hadComposer   bool
	composerIssue int
}

func attentionPriority(item row) int {
	switch {
	case item.status == "needs_check" || item.status == "blocked":
		return 0
	case item.reviewPlan != nil:
		return 1
	case item.acceptDelivery != nil:
		return 2
	default:
		return 3
	}
}

func selectNextAttention(pending []row) (row, int, bool) {
	if len(pending) == 0 {
		return row{}, -1, false
	}
	bestIdx := 0
	bestPrio := attentionPriority(pending[0])
	for i := 1; i < len(pending); i++ {
		if p := attentionPriority(pending[i]); p < bestPrio {
			bestIdx, bestPrio = i, p
		}
	}
	return pending[bestIdx], bestIdx, true
}

type row struct {
	label, detail    string
	status           string
	load             func() deskDetail
	issueNumber      int
	reviewPlan       *Issue
	acceptDelivery   *Issue
	acceptedDelivery *Issue
}

func (s Store) desk(parent context.Context, input, out *os.File) (result error) {
	if !term.IsTerminal(int(input.Fd())) || !term.IsTerminal(int(out.Fd())) {
		return fmt.Errorf("the workbench requires a terminal; use status for JSON")
	}
	if err := s.verifyExecutionProject(parent); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	var send *discussionSend
	runner := make(chan error, 1)
	go func() { runner <- s.run(ctx, false) }()
	defer func() {
		cancel()
		if send != nil {
			<-send.finished
		}
	}()
	fd := int(input.Fd())
	mode, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, term.Restore(fd, mode)) }()
	fmt.Fprint(out, "\x1b[?1049h\x1b[?2004h")
	defer fmt.Fprint(out, "\x1b[?2004l\x1b[?1049l")
	mouseEnabled := os.Getenv("BEAN_NO_MOUSE") != "1"
	if mouseEnabled {
		fmt.Fprint(out, deskMouseEnable)
	}
	defer func() {
		if mouseEnabled {
			fmt.Fprint(out, deskMouseDisable)
		}
	}()
	setMouse := func(on bool) {
		if on == mouseEnabled {
			return
		}
		mouseEnabled = on
		if mouseEnabled {
			fmt.Fprint(out, deskMouseEnable)
		} else {
			fmt.Fprint(out, deskMouseDisable)
		}
	}
	ticks := time.NewTicker(500 * time.Millisecond)
	defer ticks.Stop()
	replyTicks := time.NewTicker(125 * time.Millisecond)
	defer replyTicks.Stop()
	resize, stopResize := watchDeskResize()
	defer stopResize()
	type reading struct {
		key deskKey
		err error
	}
	inputReader := bufio.NewReader(deskTerminalReader{input})
	key := make(chan reading, 1)
	keys := func() {
		go func() {
			event, err := readDeskKey(inputReader, fd)
			key <- reading{event, err}
		}()
	}
	var composer *discussionComposer
	var received <-chan struct{}
	var finished <-chan discussionSendResult
	clearSentDraft := func() error {
		composer.draft = discussionDraft{}
		return composer.checkpoint()
	}
	issueViews := make(map[int]*issueDiscussionView)
	var discussion *issueDiscussionView
	var confirmation *deskConfirmation
	var applyAction *deskApplyAction
	defer func() {
		if composer != nil {
			result = errors.Join(result, composer.close())
		}
	}()
	keys()
	page, selected, offset := 0, 0, 0
	var selectedIssue int
	menuSelection, menuNotice := -1, ""
	menuFilter := ""
	menuModelAgent := ""
	var menuModelEntries []deskMenuEntry
	menuWide := false
	conversationsHidden := false
	closeMenu := func() {
		menuSelection = -1
		menuFilter = ""
		menuNotice = ""
		menuModelAgent = ""
		menuModelEntries = nil
	}
	var display deskRenderer
	var mainHistory discussionHistoryView
	requireConfirmationReview := func() {
		confirmation.reviewRequired = true
		display = deskRenderer{}
	}
	var detail deskDetail
	notice := ""
	appearance := deskAppearance{color: os.Getenv("NO_COLOR") == ""}
	var mainNotice string
	var state State
	var pendingItems []row
	var inboxItems []row
	var attentionReturn *deskReturnState
	refreshState := true
	openComposer := func(number int) {
		var err error
		composer, err = s.openDiscussionComposer(number)
		notice = ""
		if err != nil {
			notice = err.Error()
		}
		refreshState = true
	}
	closeComposer := func() error {
		if err := composer.checkpoint(); err != nil {
			return err
		}
		composer.unlock()
		composer = nil
		return nil
	}
	openComposer(0)
	for {
		if detail.patch == "" {
			appearance.layout = nil // Release formatted rows when leaving the patch.
		} else if appearance.layout == nil {
			appearance.layout = &deskDetailLayout{}
		}
		columns, height, _ := term.GetSize(int(out.Fd()))
		var confirmationResize <-chan os.Signal
		signaledResize := false
		select {
		case <-resize:
			signaledResize = true
		default:
		}
		if confirmation != nil && confirmation.command != "" {
			confirmationResize = resize
			if signaledResize || display.rows != nil && (columns != display.columns || height != display.height) {
				requireConfirmationReview()
			}
		}
		if composer == nil || refreshState {
			latest, readErr := s.read()
			if readErr == nil {
				state = latest
				pending, history := s.inboxEntries(state)
				pendingItems = pending
				appearance.pending = len(pending)
				appearance.rollup = computeDeskRollup(state, pending)
				inboxItems = append(pending, history...)
			} else if composer == nil || composer.issue == 0 {
				return readErr
			} else if notice == "" {
				notice = readErr.Error()
			}
			refreshState = false
		}
		issue, _ := state.current()
		wide := columns >= deskSidebarMinColumns && height >= 8
		showSidebar := wide && !conversationsHidden && menuSelection < 0 && confirmation == nil && (applyAction == nil || !applyAction.confirming) &&
			(page == 0 || page == 1 || page == 3)
		contentColumns := columns
		if showSidebar {
			contentColumns -= deskSidebarSpace
		}
		var items []row
		if composer == nil {
			if page == inboxPage {
				items = inboxItems
			} else {
				items = s.rows(state, issue, page)
			}
			// New issues can move an explicitly selected issue to a different row.
			if selectedIssue != 0 && (selected >= len(items) || items[selected].issueNumber != selectedIssue) {
				number := selectedIssue
				selectedIssue = 0
				for index, item := range items {
					if item.issueNumber == number {
						selected, selectedIssue = index, number
						break
					}
				}
			}
			if selected >= len(items) && len(items) != 0 {
				selected = len(items) - 1
			}
		}
		var reply []string
		var refresh <-chan time.Time
		inMain := page == 0 && discussion == nil
		if inMain && mainNotice != "" {
			notice, mainNotice = mainNotice, ""
		}
		if send != nil && inMain && detail == (deskDetail{}) {
			refresh = replyTicks.C
			reply = send.replyLines(contentColumns, received != nil)
		}
		var screen string
		var activeDiscussion *Issue
		var discussionAnchors []detailAnchor
		var menu []deskMenuEntry
		var confirmationAction rune
		var applyConfirmKey rune
		if menuSelection >= 0 {
			var allMenu []deskMenuEntry
			heading := "Go to / Command"
			if menuModelAgent != "" {
				allMenu = menuModelEntries
				heading = fmt.Sprintf("Select model for %s", menuModelAgent)
			} else {
				allMenu = buildDeskMenuEntries(state, menuWide, conversationsHidden, mouseEnabled)
			}
			menu = filterDeskMenuEntries(allMenu, menuFilter)
			if menuFilter != "" {
				heading += "  ·  Filter: " + menuFilter
			}
			if len(menu) == 0 {
				menuSelection = 0
			} else if menuSelection >= len(menu) {
				menuSelection = len(menu) - 1
			}
			items := make([]row, len(menu))
			for n, option := range menu {
				items[n].label = option.label
			}
			screen = appearance.renderDeskPage(state, issue, items, columns, height, page, menuSelection, 0, deskDetail{}, menuNotice,
				heading, "Filter  ↑↓ Select  Enter Run  Esc Back", nil)
		} else if composer != nil && composer.issue != 0 {
			opened, _ := state.issue(composer.issue)
			activeDiscussion = opened
			screen = composer.renderIssue(opened, contentColumns, height, notice, appearance.rollupLine(max(12, contentColumns)))
		} else if composer != nil {
			history := mainHistory.recentLines(state.Discussion, max(12, contentColumns)-1, max(8, height))
			screen = renderDiscussionComposer(composer.draft, state.Config.Main, history, contentColumns, height, notice, reply, appearance.rollupLine(max(12, contentColumns)))
			_, body, _ := strings.Cut(screen, "\n")
			screen = appearance.tabs(page, max(12, contentColumns)) + "\n" + body
		} else if confirmation != nil && confirmation.command != "" {
			screen, confirmationAction = confirmation.confirmationScreen(columns, height, notice)
		} else if applyAction != nil && applyAction.confirming {
			screen, applyConfirmKey = applyAction.confirmationScreen(columns, height, notice)
		} else {
			var content []string
			viewOffset, heading, footer := offset, "", ""
			if discussion != nil {
				opened, err := state.issue(discussion.number)
				if err != nil {
					discussion = nil
					notice = "Issue is unavailable"
				} else {
					issue = opened
					activeDiscussion = opened
					content, discussionAnchors, viewOffset, heading, footer = discussion.show(opened, max(12, contentColumns)-1)
				}
			}
			if confirmation != nil && confirmation.approvePlan {
				heading = fmt.Sprintf("Plan #%d awaiting approval · SHA-256", confirmation.issue)
				footer = "↑↓ Read  a Approve  q Back"
			} else if confirmation != nil {
				heading = fmt.Sprintf("#%d Delivery", confirmation.issue)
				footer = "↑↓ Read  a Accept  q Back"
			} else if applyAction != nil && detail != (deskDetail{}) {
				heading = fmt.Sprintf("#%d Accepted delivery", applyAction.issue)
				footer = "↑↓ Read  g Apply to worktree  b Apply to new branch  q Back"
			}
			if footer == "" {
				screen = appearance.renderDesk(state, issue, items, contentColumns, height, page, selected, viewOffset, detail, notice, reply)
			} else if content != nil {
				screen = appearance.renderDeskPageLines(state, issue, items, contentColumns, height, page, selected, viewOffset, content, notice, heading, footer, nil)
			} else {
				screen = appearance.renderDeskPage(state, issue, items, contentColumns, height, page, selected, viewOffset, detail, notice, heading, footer, nil)
			}
		}
		if showSidebar {
			sidebar := deskSidebar(state.Issues, activeDiscussion, page, height)
			screen = withDeskSidebar(screen, sidebar, contentColumns, height)
		}
		if err := display.paint(out, screen, columns, height); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-resize:
			if confirmationResize != nil {
				requireConfirmationReview()
			}
		case err := <-runner:
			if err != nil {
				notice = err.Error()
			}
		case <-refresh:
		case <-received:
			received = nil
			refreshState = true
			if err := clearSentDraft(); err != nil {
				notice = err.Error()
			}
			keys()
		case result := <-finished:
			refreshState = true
			if notice == discussionReplyPendingNotice {
				notice = ""
			}
			if received != nil {
				if result.sent {
					result.err = errors.Join(result.err, clearSentDraft())
				}
				keys()
			}
			received, finished, send = nil, nil, nil
			if result.err != nil {
				mainNotice = result.err.Error()
			}
		case <-ticks.C:
			refreshState = true
			if composer != nil {
				if err := composer.checkpoint(); err != nil {
					notice = err.Error()
				}
			}
		case event := <-key:
			if errors.Is(event.err, io.EOF) || event.key.value == 3 || event.key.value == 4 {
				return nil
			}
			if event.err != nil {
				return event.err
			}
			if event.key.value == '\x10' && (confirmation == nil || confirmation.command == "") && (applyAction == nil || !applyAction.confirming) {
				if menuSelection < 0 {
					menuSelection, menuWide = 0, wide
					menuFilter, menuNotice, menuModelAgent, menuModelEntries = "", "", "", nil
				} else {
					closeMenu()
				}
				keys()
				continue
			}
			if event.key.value == '\x0e' && menuSelection < 0 && confirmation == nil && (applyAction == nil || !applyAction.confirming) {
				if latest, readErr := s.read(); readErr == nil {
					state = latest
					pending, history := s.inboxEntries(state)
					pendingItems = pending
					appearance.pending = len(pending)
					appearance.rollup = computeDeskRollup(state, pending)
					inboxItems = append(pending, history...)
				}
				target, targetIndex, ok := selectNextAttention(pendingItems)
				if !ok {
					notice = nothingNeedsAttentionNotice
					keys()
					continue
				}
				ret := &deskReturnState{
					page:          page,
					selected:      selected,
					offset:        offset,
					selectedIssue: selectedIssue,
					discussion:    discussion,
				}
				if composer != nil {
					ret.hadComposer = true
					ret.composerIssue = composer.issue
					if err := closeComposer(); err != nil {
						notice = err.Error()
						keys()
						continue
					}
				}
				if attentionReturn == nil {
					attentionReturn = ret
				}
				discussion = nil
				page, selected, offset, notice = inboxPage, targetIndex, 0, ""
				detail, confirmation = s.openDeskDetail(target)
				keys()
				continue
			}
			runMenuEntry := func(entry deskMenuEntry) {
				switch entry.kind {
				case menuToggleSidebar:
					conversationsHidden = !conversationsHidden
					closeMenu()
				case menuToggleMouse:
					setMouse(!mouseEnabled)
					if mouseEnabled {
						notice = "Mouse support enabled"
					} else {
						notice = "Mouse support disabled"
					}
					closeMenu()
				case menuSwitchMain:
					if err := s.switchMain(entry.agent); err != nil {
						menuNotice = err.Error()
						return
					}
					refreshState = true
					notice = "Main Agent switched to " + entry.agent
					closeMenu()
				case menuPickModelAgent:
					queryCtx, queryCancel := context.WithTimeout(ctx, 10*time.Second)
					catalog, err := s.models(queryCtx, entry.agent)
					queryCancel()
					if err != nil {
						menuNotice = err.Error()
						return
					}
					models := parseModelCatalog(catalog)
					if len(models) == 0 {
						menuNotice = fmt.Sprintf("No selectable models returned for %s", entry.agent)
						return
					}
					menuModelAgent = entry.agent
					menuModelEntries = make([]deskMenuEntry, 0, len(models)+1)
					for _, m := range models {
						menuModelEntries = append(menuModelEntries, deskMenuEntry{
							label: m,
							kind:  menuSelectModel,
							agent: entry.agent,
							model: m,
						})
					}
					menuModelEntries = append(menuModelEntries, deskMenuEntry{label: "← Back", kind: menuBackToRoot})
					menuFilter, menuNotice, menuSelection = "", "", 0
				case menuSelectModel:
					if err := s.useModel(entry.agent, entry.model); err != nil {
						menuNotice = err.Error()
						return
					}
					refreshState = true
					notice = fmt.Sprintf("Model for %s set to %s", entry.agent, entry.model)
					closeMenu()
				case menuBackToRoot:
					menuModelAgent, menuModelEntries, menuFilter, menuNotice, menuSelection = "", nil, "", "", 0
				case menuShowHelp:
					if composer != nil {
						if err := closeComposer(); err != nil {
							menuNotice = err.Error()
							return
						}
					}
					discussion, confirmation = nil, nil
					detail = deskDetail{text: deskHelpText()}
					offset, notice = 0, ""
					closeMenu()
				case menuPage:
					destination := entry.page
					if destination == 0 && composer != nil && composer.issue == 0 {
						closeMenu()
						return
					}
					if composer != nil {
						if err := closeComposer(); err != nil {
							menuNotice = err.Error()
							return
						}
					}
					selectedIssue = 0
					if destination == 1 && discussion != nil {
						selectedIssue = discussion.number
					}
					discussion, confirmation, applyAction, attentionReturn = nil, nil, nil, nil
					page, selected, offset, detail, notice = destination, 0, 0, deskDetail{}, ""
					closeMenu()
					if page == 0 {
						openComposer(0)
					}
				}
			}
			if menuSelection >= 0 {
				switch event.key.value {
				case '\x1b':
					if menuFilter != "" {
						menuFilter, menuSelection = "", 0
					} else if menuModelAgent != "" {
						menuModelAgent, menuModelEntries, menuNotice, menuSelection = "", nil, "", 0
					} else {
						closeMenu()
					}
				case deskUp:
					menuSelection = max(0, menuSelection-1)
				case deskDown:
					if len(menu) > 0 {
						menuSelection = min(len(menu)-1, menuSelection+1)
					}
				case '\x08', '\x7f':
					if menuFilter != "" {
						_, size := utf8.DecodeLastRuneInString(menuFilter)
						menuFilter = menuFilter[:len(menuFilter)-size]
						menuSelection = 0
					}
				case '\r', '\n':
					if len(menu) > 0 && menuSelection < len(menu) {
						runMenuEntry(menu[menuSelection])
					}
				case deskMouse:
					ev := event.key.mouse
					if !ev.release {
						switch ev.button {
						case 64:
							menuSelection = max(0, menuSelection-1)
						case 65:
							if len(menu) > 0 {
								menuSelection = min(len(menu)-1, menuSelection+1)
							}
						case 0:
							if idx, ok := deskListClickIndex(ev.row, menuSelection, len(menu), height, 0); ok {
								menuSelection = idx
								runMenuEntry(menu[idx])
							}
						}
					}
				default:
					if event.key.value > 0 && !unicode.IsControl(event.key.value) {
						menuFilter += string(event.key.value)
						menuSelection = 0
					}
				}
				keys()
				continue
			}
			if event.key.value == deskMouse {
				ev := event.key.mouse
				if ev.release || (confirmation != nil && confirmation.command != "") || (applyAction != nil && applyAction.confirming) {
					keys()
					continue
				}
				// Wheel scrolling works across discussion, detail/diff, and list views.
				if ev.button == 64 || ev.button == 65 {
					delta := -1
					if ev.button == 65 {
						delta = 1
					}
					switch {
					case discussion != nil && composer == nil:
						discussion.scroll(delta*3, discussionAnchors)
					case detail != (deskDetail{}) && composer == nil:
						maxOff := max(0, len(detail.lines(max(12, contentColumns)-1, appearance))-1)
						offset = max(0, min(maxOff, offset+delta*3))
					case composer == nil && len(items) > 0:
						selected = max(0, min(len(items)-1, selected+delta))
						if page == 1 {
							selectedIssue = items[selected].issueNumber
						}
					}
					keys()
					continue
				}
				if ev.button == 0 {
					// Sidebar click (when wide sidebar is visible).
					if showSidebar && ev.col <= deskSidebarColumns {
						targetPage, targetIssue, openMenu, ok := deskSidebarHit(state.Issues, activeDiscussion, height, ev.row)
						if ok {
							if openMenu {
								menuSelection, menuWide = 0, wide
								menuFilter, menuNotice, menuModelAgent, menuModelEntries = "", "", "", nil
							} else if targetIssue != 0 {
								if composer != nil {
									if err := closeComposer(); err != nil {
										notice = err.Error()
										keys()
										continue
									}
								}
								selectedIssue = 0
								discussion = issueViews[targetIssue]
								if discussion == nil {
									discussion = &issueDiscussionView{number: targetIssue}
									issueViews[targetIssue] = discussion
								}
								discussion.plan = false
								confirmation, detail, offset = nil, deskDetail{}, 0
								page = 1
								openComposer(targetIssue)
							} else {
								if targetPage == 0 && composer != nil && composer.issue == 0 {
									keys()
									continue
								}
								if composer != nil {
									if err := closeComposer(); err != nil {
										notice = err.Error()
										keys()
										continue
									}
								}
								discussion, confirmation = nil, nil
								selectedIssue = 0
								page, selected, offset, detail, notice = targetPage, 0, 0, deskDetail{}, ""
								if page == 0 {
									openComposer(0)
								}
							}
						}
						keys()
						continue
					}
					contentX := ev.col
					if showSidebar {
						if ev.col <= deskSidebarSpace {
							keys()
							continue
						}
						contentX = ev.col - deskSidebarSpace
					}
					// Tab bar click: row 1 in main composer, row 2 in non-composer views.
					tabRow := 2
					if composer != nil && composer.issue == 0 {
						tabRow = 1
					}
					if (composer == nil || composer.issue == 0) && ev.row == tabRow {
						if targetPage, ok := deskTabHit(appearance, page, max(12, contentColumns), contentX); ok {
							if targetPage == 0 && composer != nil && composer.issue == 0 {
								keys()
								continue
							}
							if composer != nil {
								if err := closeComposer(); err != nil {
									notice = err.Error()
									keys()
									continue
								}
							}
							discussion, confirmation = nil, nil
							selectedIssue = 0
							page, selected, offset, detail, notice = targetPage, 0, 0, deskDetail{}, ""
							if page == 0 {
								openComposer(0)
							}
						}
						keys()
						continue
					}
					// List item click on regular browse pages.
					if composer == nil && detail == (deskDetail{}) && discussion == nil && len(items) > 0 {
						if idx, ok := deskListClickIndex(ev.row, selected, len(items), height, len(reply)); ok {
							selected = idx
							if page == 1 {
								selectedIssue = items[selected].issueNumber
							}
							switch {
							case page == 0 && selected == 0:
								openComposer(0)
							case items[selected].issueNumber != 0:
								number := items[selected].issueNumber
								selectedIssue = 0
								discussion = issueViews[number]
								if discussion == nil {
									discussion = &issueDiscussionView{number: number}
									issueViews[number] = discussion
								}
								discussion.plan = false
								openComposer(number)
							case page != 5:
								detail, confirmation = s.openDeskDetail(items[selected])
								offset, notice = 0, ""
							}
						}
					}
				}
				keys()
				continue
			}
			if composer != nil {
				switch event.key.value {
				case '\x07', '\t':
					if event.key.value == '\t' && composer.issue != 0 {
						notice = composer.edit(event.key)
						break
					}
					if err := closeComposer(); err != nil {
						notice = err.Error()
					} else {
						notice = ""
						if event.key.value == '\t' {
							page, selected, detail, offset = 1, 0, deskDetail{}, 0
						}
					}
				case '\r', '\x13':
					if composer.issue != 0 {
						notice = ""
						sent, err := s.sendIssueDiscussionDraft(ctx, composer, event.key.value == '\x13')
						if sent {
							err = errors.Join(err, composer.checkpoint())
							notice = fmt.Sprintf("Message saved to issue #%d", composer.issue)
							refreshState = true
						}
						if err != nil {
							if notice != "" {
								notice += " · "
							}
							notice += err.Error()
						}
						break
					}
					if event.key.value == '\x13' {
						break
					}
					if send != nil {
						notice = discussionReplyPendingNotice
						break
					}
					send, err = s.startDiscussionDraft(ctx, composer)
					notice = ""
					if err != nil {
						notice = err.Error()
					} else {
						received, finished = send.received, send.finished
					}
				default:
					notice = composer.edit(event.key)
				}
				if received == nil {
					keys()
				}
				continue
			}
			if discussion != nil {
				switch event.key.value {
				case deskUp, deskDown:
					delta := -1
					if event.key.value == deskDown {
						delta = 1
					}
					discussion.scroll(delta, discussionAnchors)
				case 'p':
					discussion.plan = true
				case 'i':
					if !discussion.plan {
						openComposer(discussion.number)
					}
				case 'q':
					if discussion.plan {
						discussion.plan = false
					} else {
						selectedIssue = discussion.number
						discussion = nil
						notice = ""
					}
				case 'm':
					discussion, page, selected = nil, 0, 0
					openComposer(0)
				case '\t':
					discussion, page, selected = nil, (page+1)%len(sections), 0
					notice = ""
					if page == 0 {
						openComposer(0)
					}
				}
				keys()
				continue
			}
			if confirmation != nil && confirmation.command != "" {
				switch event.key.value {
				case 'a':
					if confirmationAction != 'a' {
						break
					}
					if confirmationViewportChanged(confirmationResize, int(out.Fd()), columns, height) {
						requireConfirmationReview()
					} else {
						confirmation.reviewRequired, notice = false, ""
					}
				case 'y':
					if confirmationAction != 'y' {
						break
					}
					if !stableConfirmationViewport(ctx, confirmationResize, int(out.Fd()), columns, height) {
						requireConfirmationReview()
						break
					}
					var done bool
					notice, done = s.recordDeskConfirmation(ctx, *confirmation)
					if done {
						if !confirmation.approvePlan && notice != "Delivery changed. Reopen Inbox." {
							applyAction = &deskApplyAction{issue: confirmation.issue, digest: confirmation.digest}
						}
						confirmation = nil
						attentionReturn = nil
						refreshState = true
					}
				case 'n', 'q', '\x07', '\x1b':
					confirmation.command, notice = "", ""
				}
				keys()
				continue
			}
			if applyAction != nil && applyAction.confirming {
				switch event.key.value {
				case 'y':
					if applyConfirmKey != 'y' {
						break
					}
					res, err := s.ApplyAcceptedPatch(ctx, applyAction.issue, applyAction.digest, applyAction.branch)
					applyAction.confirming = false
					applyAction.branch = ""
					applyAction.files = nil
					if err != nil {
						notice = err.Error()
					} else if res.Created {
						notice = fmt.Sprintf("Applied #%d to new branch %s (%d files)", res.Issue, res.Branch, res.FileCount)
					} else {
						notice = fmt.Sprintf("Applied #%d to %s (%d files)", res.Issue, res.Branch, res.FileCount)
					}
					refreshState = true
				case 'n', 'q', '\x07', '\x1b':
					applyAction.confirming = false
					applyAction.branch = ""
					applyAction.files = nil
					notice = ""
				}
				keys()
				continue
			}
			switch event.key.value {
			case 'a':
				if confirmation != nil {
					confirmation.command, confirmation.reviewRequired, notice = rand.Text(), false, ""
				}
			case 'g', 'b':
				if confirmation == nil && applyAction != nil && detail != (deskDetail{}) {
					branch := ""
					if event.key.value == 'b' {
						branch = fmt.Sprintf("bean/issue-%d", applyAction.issue)
					}
					res, err := s.CheckAcceptedPatch(ctx, applyAction.issue, applyAction.digest, branch)
					if err != nil {
						notice = err.Error()
					} else {
						applyAction.branch = branch
						applyAction.files = res.Files
						applyAction.confirming = true
						notice = ""
					}
				}
			case deskUp, deskDown:
				delta := -1
				if event.key.value == deskDown {
					delta = 1
				}
				if detail != (deskDetail{}) {
					offset = max(0, min(len(detail.lines(max(12, contentColumns)-1, appearance))-1, offset+delta))
				} else {
					selected = max(0, min(len(items)-1, selected+delta))
					if page == 1 && len(items) != 0 {
						selectedIssue = items[selected].issueNumber
					}
				}
			case 'q':
				if detail == (deskDetail{}) {
					return nil
				}
				detail, offset, confirmation, applyAction = deskDetail{}, 0, nil, nil
				if attentionReturn != nil {
					ret := attentionReturn
					attentionReturn = nil
					page, selected, offset, selectedIssue = ret.page, ret.selected, ret.offset, ret.selectedIssue
					discussion = ret.discussion
					notice = ""
					if ret.hadComposer {
						openComposer(ret.composerIssue)
					}
				}
			case '\t':
				page, selected, detail, offset = (page+1)%len(sections), 0, deskDetail{}, 0
				selectedIssue = 0
				confirmation, applyAction, attentionReturn = nil, nil, nil
				if page == 0 {
					openComposer(0)
				}
			case '\r', '\n':
				switch {
				case page == 0 && selected == 0 && detail == (deskDetail{}):
					openComposer(0)
				case page == 5 && detail == (deskDetail{}):
					if err := state.verifyExecutionProject(ctx); err != nil {
						notice = err.Error()
						break
					}
					if mouseEnabled {
						fmt.Fprint(out, deskMouseDisable)
					}
					fmt.Fprint(out, "\x1b[?2004l")
					term.Restore(fd, mode)
					cmd := exec.CommandContext(ctx, "/bin/sh", "-i")
					cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = state.Repository, input, out, out
					if err = cmd.Run(); err != nil {
						notice = err.Error()
					}
					if _, err = term.MakeRaw(fd); err != nil {
						return err
					}
					fmt.Fprint(out, "\x1b[?2004h")
					if mouseEnabled {
						fmt.Fprint(out, deskMouseEnable)
					}
					display = deskRenderer{}
				case len(items) != 0 && detail == (deskDetail{}) && items[selected].issueNumber != 0:
					number := items[selected].issueNumber
					selectedIssue = 0
					discussion = issueViews[number]
					if discussion == nil {
						discussion = &issueDiscussionView{number: number}
						issueViews[number] = discussion
					}
					discussion.plan = false
					openComposer(number)
				case len(items) != 0 && detail == (deskDetail{}):
					detail, confirmation = s.openDeskDetail(items[selected])
					applyAction = nil
					if confirmation == nil && items[selected].acceptedDelivery != nil && detail.patch != "" {
						acc := items[selected].acceptedDelivery
						applyAction = &deskApplyAction{issue: acc.Number, digest: acc.Final}
					}
					offset, notice = 0, ""
				}
			}
			keys()
		}
	}
}

func (s Store) sendIssueDiscussionDraft(ctx context.Context, composer *discussionComposer, deliver bool) (bool, error) {
	if err := composer.prepareSend(); err != nil {
		return false, err
	}
	d := &composer.draft
	var err error
	if deliver {
		err = s.recordIssueMessage(ctx, composer.issue, d.Text, d.MessageID)
	} else {
		err = s.commentDiscussionCommand(composer.issue, "", d.Text, d.MessageID)
	}
	if err != nil && !errors.Is(err, errDiscussionAlreadyReceived) {
		return false, err
	}
	*d = discussionDraft{}
	return true, nil
}

func (s Store) submitDiscussionText(ctx context.Context, text, id string) error {
	return s.submitDiscussionTextWithUpdates(ctx, text, id, nil)
}

func (s Store) submitDiscussionTextWithUpdates(ctx context.Context, text, id string, send *discussionSend) error {
	var received func()
	var observe func(codex.TurnUpdate)
	if send != nil {
		received = func() { close(send.received) }
		observe = send.update
	}
	var err error
	if strings.ContainsRune(text, '\n') {
		_, err = s.discussMessageWithUpdates(ctx, text, false, id, received, observe)
		return err
	}
	head, rest, _ := strings.Cut(strings.TrimSpace(text), " ")
	switch head {
	case "/approve":
		err = s.approveDiscussionCommand(ctx, strings.TrimSpace(rest), id)
	case "/accept":
		fields := strings.Fields(rest)
		if len(fields) != 2 {
			return errors.New("Use /accept ISSUE SHA256")
		}
		var issue int
		issue, err = positive(fields[0])
		if err == nil {
			err = s.acceptDiscussionCommand(issue, fields[1], id)
		}
	case "/plan":
		_, err = s.discussMessageWithUpdates(ctx, rest, true, id, received, observe)
	case "/comment":
		number, parts, ok := strings.Cut(rest, " ")
		task, message, hasMessage := strings.Cut(parts, " ")
		if !ok || !hasMessage {
			return errors.New("Use /comment ISSUE TASK|- MESSAGE")
		}
		var issue int
		issue, err = positive(number)
		if err == nil {
			if task == "-" {
				task = ""
			}
			err = s.commentDiscussionCommand(issue, task, message, id)
		}
	case "/retry":
		task, evidence, _ := strings.Cut(rest, " ")
		err = s.retryDiscussionCommand(task, evidence, id)
	case "/main":
		err = s.switchMainDiscussionCommand(strings.TrimSpace(rest), id)
	default:
		_, err = s.discussMessageWithUpdates(ctx, text, false, id, received, observe)
	}
	return err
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
			status := i.Phase
			if i.Phase == "draft" && !i.Approved {
				status = "awaiting_approval"
			}
			items = append(items, row{label: fmt.Sprintf("#%d  %s  %s", i.Number, i.Phase, i.Plan.Goal), status: status, issueNumber: i.Number})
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
				items = append(items, row{label: label + "  " + reason, status: run.Status, load: func() deskDetail {
					parts := []string{t.Title + "\n" + t.Brief, reason}
					for _, attempt := range run.Attempts {
						parts = append(parts, deskAttemptText(attempt))
					}
					return deskDetail{text: strings.Join(parts, "\n\n")}
				}})
			}
		}
	case 2:
		for _, name := range sortedKeys(st.Config.Agents) {
			a := st.Config.Agents[name]
			items = append(items, row{label: strings.TrimSpace(name + "  " + a.Kind + "  " + a.Model), detail: agentSessions(issue, name)})
		}
	case inboxPage:
		return s.inboxRows(st)
	case 4:
		for _, name := range st.Config.Knowledge {
			items = append(items, row{label: name, load: func() deskDetail {
				base := ""
				if issue != nil {
					base = issue.Plan.Base
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := st.verifyExecutionProject(ctx); err != nil {
					return deskDetail{text: err.Error()}
				}
				if base == "" {
					base, _ = head(ctx, st.Repository)
				}
				body, err := committed(ctx, st.Repository, base, name)
				if err != nil {
					return deskDetail{text: err.Error()}
				}
				return deskDetail{text: body}
			}})
		}
	case 5:
		items = append(items, row{label: "Open project shell"})
	}
	return items
}

func (s Store) inboxRows(st State) []row {
	pending, history := s.inboxEntries(st)
	return append(pending, history...)
}

func (s Store) inboxEntries(st State) (pending, history []row) {
	for n := len(st.Issues) - 1; n >= 0; n-- {
		i := st.Issues[n]
		current := n == len(st.Issues)-1
		if current && !i.Approved && i.Phase == "draft" {
			pending = append(pending, row{
				label:      fmt.Sprintf("Review plan  #%d  %s", i.Number, i.Plan.Goal),
				status:     "awaiting_approval",
				reviewPlan: &i,
				load:       func() deskDetail { return deskDetail{text: deskPlanText(i)} },
			})
		}
		if i.Final != "" {
			final := s.deliveryRow(i, "integration", 1, i.Final)
			final.status = i.Phase
			switch {
			case i.Phase == "awaiting_acceptance" && !i.Accepted:
				final.label = "Accept delivery  " + final.label
				final.acceptDelivery = &i
				pending = append(pending, final)
			case current && i.Phase == "blocked":
				final.label = fmt.Sprintf("Check integration  #%d  %s", i.Number, i.Reason)
				pending = append(pending, final)
			default:
				if i.Accepted {
					acceptedCopy := i
					final.acceptedDelivery = &acceptedCopy
				}
				history = append(history, final)
			}
		} else if current && i.Phase == "needs_check" {
			reason := fmt.Sprintf("Check integration  #%d / 1  %s", i.Number, i.Reason)
			pending = append(pending, row{label: reason, detail: reason, status: i.Phase})
		}
		for _, t := range i.Plan.Tickets {
			run := i.Runs[t.ID]
			if current && i.Phase == "working" && (run.Status == "needs_check" || run.Status == "blocked") && len(run.Attempts) > 0 {
				attempt := run.Attempts[len(run.Attempts)-1]
				title := fmt.Sprintf("Check attempt  #%d  %s / %d", i.Number, t.ID, attempt.Number)
				pending = append(pending, row{label: title + "  " + run.Reason, status: run.Status, load: func() deskDetail {
					return deskDetail{text: title + "\n" + t.Title + "\n" + run.Reason + "\n\n" + deskAttemptText(attempt)}
				}})
			}
			for _, a := range run.Attempts {
				if a.Candidate != "" {
					history = append(history, s.deliveryRow(i, t.ID, a.Number, a.Candidate))
				}
			}
		}
	}
	return pending, history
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
	return row{label: fmt.Sprintf("#%d  %s / %d  %.12s", i.Number, task, attempt, sha), status: "history", load: func() deskDetail {
		detail, err := s.deliveryDetail(i, task, attempt, sha)
		if err != nil {
			return deskDetail{text: err.Error()}
		}
		return detail
	}}
}

func (a deskAppearance) renderDesk(st State, issue *Issue, rows []row, width, height, page, selected, offset int, detail deskDetail, notice string, reply []string) string {
	footer := "↑↓ Navigate  Enter Open  Tab Switch  q Back"
	if width >= 57 {
		footer = "↑↓ Navigate  Enter Open  Ctrl+N Next  Tab Switch  q Back"
	}
	return a.renderDeskPage(st, issue, rows, width, height, page, selected, offset, detail, notice,
		sections[page], footer, reply)
}

func (a deskAppearance) renderDeskPage(st State, issue *Issue, rows []row, width, height, page, selected, offset int, detail deskDetail, notice, heading, footer string, reply []string) string {
	var content []string
	if detail != (deskDetail{}) {
		content = detail.lines(max(12, width)-1, a)
	}
	return a.renderDeskPageLines(st, issue, rows, width, height, page, selected, offset, content, notice, heading, footer, reply)
}

func (a deskAppearance) renderDeskPageLines(st State, issue *Issue, rows []row, width, height, page, selected, offset int, content []string, notice, heading, footer string, reply []string) string {
	width, height = max(12, width), max(8, height)
	title := "BeanAgent  ·  " + filepath.Base(st.Repository)
	if issue != nil {
		title += fmt.Sprintf("  ·  #%d %s", issue.Number, issue.Phase)
	}
	lines := []string{deskLine(title, width), a.tabs(page, width), deskLine(heading, width)}
	noticeRows := 0
	if notice != "" {
		noticeRows = 1
	}
	size := max(1, height-5-len(reply)-noticeRows)
	if len(content) != 0 {
		offset := min(offset, len(content)-1)
		lines = append(lines, content[offset:min(len(content), offset+size)]...)
	} else {
		start := max(0, selected-size+1)
		for n := start; n < min(len(rows), start+size); n++ {
			prefix := "  "
			if n == selected {
				prefix = "› "
			}
			if rows[n].status != "" {
				lines = append(lines, prefix+a.statusIcon(rows[n].status)+" "+deskLine(rows[n].label, width-4))
			} else {
				lines = append(lines, deskLine(prefix+rows[n].label, width))
			}
		}
	}
	for _, line := range reply {
		lines = append(lines, deskLine(line, width))
	}
	if notice != "" {
		lines = append(lines, deskLine(notice, width))
	}
	lines = append(lines, a.rollupLine(width), deskLine(footer, width))
	return strings.Join(lines, "\n")
}

func deskLine(line string, width int) string {
	display := detailLines(line, width-1)
	if len(display) > 1 {
		return detailLines(line, width-2)[0] + "…"
	}
	return display[0]
}
