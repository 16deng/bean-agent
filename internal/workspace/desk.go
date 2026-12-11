package workspace

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/adapter/codex"
	"golang.org/x/term"
)

var sections = []string{"Discussion", "Issues", "Agents", "Inbox", "Knowledge", "Terminal"}

type deskMenuEntry struct {
	label string
	page  int
}

var deskMenu = []deskMenuEntry{
	{label: "Main conversation", page: 0},
	{label: "Issues", page: 1},
	{label: "Inbox", page: 3},
}

const discussionReplyPendingNotice = "Wait for the current reply before sending."

type row struct {
	label, detail  string
	load           func() string
	issueNumber    int
	reviewPlan     *Issue
	acceptDelivery *Issue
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
	var issueDelivery *deskIssueDelivery
	var confirmation *deskConfirmation
	defer func() {
		if composer != nil {
			result = errors.Join(result, composer.close())
		}
	}()
	keys()
	page, selected, offset := 0, 0, 0
	menuSelection, menuNotice := -1, ""
	menuWide := false
	conversationsHidden := false
	var display deskRenderer
	var mainHistory discussionHistoryView
	requireConfirmationReview := func() {
		confirmation.reviewRequired = true
		display = deskRenderer{}
	}
	detail, notice := "", ""
	var mainNotice string
	var state State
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
			} else if composer == nil || composer.issue == 0 {
				return readErr
			} else if notice == "" {
				notice = readErr.Error()
			}
			refreshState = false
		}
		issue, _ := state.current()
		wide := columns >= deskSidebarMinColumns && height >= 8
		showSidebar := wide && !conversationsHidden && menuSelection < 0 && issueDelivery == nil && confirmation == nil &&
			(page == 0 || page == 1 || page == 3)
		contentColumns := columns
		if showSidebar {
			contentColumns -= deskSidebarSpace
		}
		var items []row
		if composer == nil && issueDelivery == nil {
			items = s.rows(state, issue, page)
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
		if send != nil && inMain && detail == "" {
			refresh = replyTicks.C
			reply = send.replyLines(contentColumns, received != nil)
		}
		var screen string
		var activeDiscussion *Issue
		var discussionAnchors []detailAnchor
		var menu []deskMenuEntry
		var confirmationAction rune
		if menuSelection >= 0 {
			menu = deskMenu
			if menuWide {
				label := "Hide conversations"
				if conversationsHidden {
					label = "Show conversations"
				}
				menu = append(menu, deskMenuEntry{label: label, page: deskToggleConversations})
			}
			if discussion != nil {
				issue, _ = state.issue(discussion.number)
				menu = append(menu, deskMenuEntry{label: "Delivery, checks and diff", page: deskOpenIssueDelivery})
			}
			items := make([]row, len(menu))
			for n, option := range menu {
				items[n].label = option.label
			}
			screen = renderDeskPage(state, issue, items, columns, height, page, menuSelection, 0, "", menuNotice,
				"Go to", "↑↓ Select  Enter Open  Esc Back", nil)
		} else if issueDelivery == nil && composer != nil && composer.issue != 0 {
			opened, _ := state.issue(composer.issue)
			activeDiscussion = opened
			screen = composer.renderIssue(opened, contentColumns, height, notice)
		} else if issueDelivery == nil && composer != nil {
			history := mainHistory.recentLines(state.Discussion, max(12, contentColumns)-1, max(8, height))
			screen = renderDiscussionComposer(composer.draft, state.Config.Main, history, contentColumns, height, notice, reply)
		} else if confirmation != nil && confirmation.command != "" {
			screen, confirmationAction = confirmation.confirmationScreen(columns, height, notice)
		} else {
			var content []string
			viewOffset, heading, footer := offset, "", ""
			if issueDelivery != nil {
				issue = nil
				heading, footer = fmt.Sprintf("#%d Delivery", issueDelivery.issue), "↑↓ Read  q Back"
			} else if discussion != nil {
				opened, err := state.issue(discussion.number)
				if err != nil {
					discussion = nil
					notice = "Issue is unavailable"
				} else {
					issue = opened
					activeDiscussion = opened
					content, discussionAnchors, viewOffset, heading, footer = discussion.show(opened, max(12, contentColumns)-1)
					heading += "  Ctrl+P Menu"
				}
			}
			if confirmation != nil && confirmation.approvePlan {
				heading = fmt.Sprintf("Plan #%d awaiting approval", confirmation.issue)
				footer = "↑↓ Read  a Approve  q Back"
			} else if confirmation != nil {
				heading = fmt.Sprintf("#%d Delivery", confirmation.issue)
				footer = "↑↓ Read  a Accept  q Back"
			}
			if footer == "" {
				screen = renderDesk(state, issue, items, contentColumns, height, page, selected, viewOffset, detail, notice, reply)
			} else if content != nil {
				screen = renderDeskPageLines(state, issue, items, contentColumns, height, page, selected, viewOffset, content, notice, heading, footer, nil)
			} else {
				screen = renderDeskPage(state, issue, items, contentColumns, height, page, selected, viewOffset, detail, notice, heading, footer, nil)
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
			if event.key.value == '\x10' && issueDelivery == nil && (confirmation == nil || confirmation.command == "") {
				if menuSelection < 0 {
					menuSelection, menuWide = 0, wide
				} else {
					menuSelection = -1
				}
				menuNotice = ""
				keys()
				continue
			}
			if menuSelection >= 0 {
				switch event.key.value {
				case '\x1b':
					menuSelection = -1
				case deskUp:
					menuSelection = max(0, menuSelection-1)
				case deskDown:
					menuSelection = min(len(menu)-1, menuSelection+1)
				case '\r', '\n':
					destination := menu[menuSelection].page
					if destination == deskOpenIssueDelivery {
						body, action, err := s.openIssueDelivery(discussion.number)
						if err != nil {
							menuNotice = err.Error()
							break
						}
						// Retain the editor lease and the original reading position.
						issueDelivery = &deskIssueDelivery{issue: discussion.number, returnNotice: notice}
						detail, confirmation, notice, offset, menuSelection = body, action, "", 0, -1
						break
					}
					if destination == deskToggleConversations {
						conversationsHidden = !conversationsHidden
						menuSelection = -1
						break
					}
					if destination == 0 && composer != nil && composer.issue == 0 {
						menuSelection = -1
						break
					}
					if composer != nil {
						if err := closeComposer(); err != nil {
							menuNotice = err.Error()
							break
						}
					}
					discussion, confirmation = nil, nil
					page, selected, offset, detail, notice = destination, 0, 0, "", ""
					menuSelection = -1
					if page == 0 {
						openComposer(0)
					}
				}
				keys()
				continue
			}
			if composer != nil && issueDelivery == nil {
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
							page, selected, detail, offset = 1, 0, "", 0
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
			if discussion != nil && issueDelivery == nil {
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
						for index, item := range items {
							if item.issueNumber == discussion.number {
								selected = index
								break
							}
						}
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
						confirmation = nil
					}
				case 'n', 'q', '\x07', '\x1b':
					confirmation.command, notice = "", ""
				}
				keys()
				continue
			}
			switch event.key.value {
			case 'a':
				if confirmation != nil {
					confirmation.command, confirmation.reviewRequired, notice = rand.Text(), false, ""
				}
			case deskUp, deskDown:
				delta := -1
				if event.key.value == deskDown {
					delta = 1
				}
				if detail != "" {
					offset = max(0, min(len(detailLines(detail, max(12, contentColumns)-1))-1, offset+delta))
				} else {
					selected = max(0, min(len(items)-1, selected+delta))
				}
			case 'q', '\x1b':
				if issueDelivery != nil {
					notice, issueDelivery = issueDelivery.returnNotice, nil
				} else if event.key.value == '\x1b' {
					break
				} else if detail == "" {
					return nil
				}
				detail, offset, confirmation = "", 0, nil
			case '\t':
				if issueDelivery != nil {
					break
				}
				page, selected, detail, offset = (page+1)%len(sections), 0, "", 0
				confirmation = nil
				if page == 0 {
					openComposer(0)
				}
			case '\r', '\n':
				switch {
				case page == 0 && selected == 0 && detail == "":
					openComposer(0)
				case page == 5 && detail == "":
					if err := state.verifyExecutionProject(ctx); err != nil {
						notice = err.Error()
						break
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
					display = deskRenderer{}
				case len(items) != 0 && detail == "" && items[selected].issueNumber != 0:
					number := items[selected].issueNumber
					discussion = issueViews[number]
					if discussion == nil {
						discussion = &issueDiscussionView{number: number}
						issueViews[number] = discussion
					}
					discussion.plan = false
					openComposer(number)
				case len(items) != 0 && detail == "":
					detail, confirmation = s.openDeskDetail(items[selected])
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
			items = append(items, row{label: fmt.Sprintf("#%d  %s  %s", i.Number, i.Phase, i.Plan.Goal), issueNumber: i.Number})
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
				if err := st.verifyExecutionProject(ctx); err != nil {
					return err.Error()
				}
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
				label:      fmt.Sprintf("Review plan  #%d  %s", i.Number, i.Plan.Goal),
				reviewPlan: &i,
				load: func() string {
					plan, _ := json.MarshalIndent(i.Plan, "", "  ")
					return i.Digest + "\n\n" + string(plan)
				},
			})
		}
		if i.Final != "" {
			final := s.deliveryRow(i, "integration", 1, i.Final)
			switch {
			case i.deliveryAcceptancePending():
				final.label = "Accept delivery  " + final.label
				final.acceptDelivery = &i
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
		detail, err := s.deliveryDetail(i, task, attempt, sha)
		if err != nil {
			return err.Error()
		}
		return detail
	}}
}

func renderDesk(st State, issue *Issue, rows []row, width, height, page, selected, offset int, detail, notice string, reply []string) string {
	return renderDeskPage(st, issue, rows, width, height, page, selected, offset, detail, notice,
		sections[page], "↑↓ Navigate  Enter Open  Tab Switch  q Back", reply)
}

func renderDeskPage(st State, issue *Issue, rows []row, width, height, page, selected, offset int, detail, notice, heading, footer string, reply []string) string {
	var content []string
	if detail != "" {
		content = detailLines(detail, max(12, width)-1)
	}
	return renderDeskPageLines(st, issue, rows, width, height, page, selected, offset, content, notice, heading, footer, reply)
}

func renderDeskPageLines(st State, issue *Issue, rows []row, width, height, page, selected, offset int, content []string, notice, heading, footer string, reply []string) string {
	width, height = max(12, width), max(8, height)
	title := "BeanAgent  ·  " + filepath.Base(st.Repository)
	if issue != nil {
		title += fmt.Sprintf("  ·  #%d %s", issue.Number, issue.Phase)
	}
	header := strings.Join(sections, "  ")
	if utf8.RuneCountInString(header) >= width {
		header = fmt.Sprintf("%s  (%d/%d)", sections[page], page+1, len(sections))
	}
	lines := []string{title, header, heading}
	size := height - 5 - len(reply)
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
			lines = append(lines, prefix+rows[n].label)
		}
	}
	lines = append(lines, reply...)
	if notice != "" {
		lines = append(lines, notice)
	}
	lines = append(lines, footer)
	for n, line := range lines {
		lines[n] = deskLine(line, width)
	}
	return strings.Join(lines, "\n")
}

func deskLine(line string, width int) string {
	display := detailLines(line, width-1)
	if len(display) > 1 {
		return detailLines(line, width-2)[0] + "…"
	}
	return display[0]
}
