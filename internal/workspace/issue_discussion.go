package workspace

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

type issueDiscussionView struct {
	number    int
	plan      bool
	historyAt detailAnchor
	planAt    detailAnchor
}

func (v *issueDiscussionView) anchor() *detailAnchor {
	if v.plan {
		return &v.planAt
	}
	return &v.historyAt
}

func (v *issueDiscussionView) scroll(delta int, anchors []detailAnchor) {
	anchor := v.anchor()
	row := detailRowAt(anchors, *anchor)
	next := max(0, min(len(anchors)-1, row+delta))
	if next != row {
		*anchor = anchors[next]
	}
}

func (v *issueDiscussionView) show(issue *Issue, columns int) (lines []string, anchors []detailAnchor, offset int, heading, footer string) {
	var text string
	if v.plan {
		data, _ := json.MarshalIndent(issue, "", "  ")
		text = fmt.Sprintf("SHA256 %s\n\n%s", issue.Digest, data)
		heading, footer = fmt.Sprintf("#%d Plan", issue.Number), "↑↓ Scroll  q Discussion  m Main"
	} else {
		text = issueDiscussionText(issue)
		heading, footer = fmt.Sprintf("#%d Issue discussion", issue.Number), "i Write  ↑↓  p Plan  m Main  q Back"
	}
	lines = layoutDetail(text, columns, &anchors)
	return lines, anchors, detailRowAt(anchors, *v.anchor()), heading, footer
}

func detailRowAt(anchors []detailAnchor, target detailAnchor) int {
	after := sort.Search(len(anchors), func(row int) bool {
		anchor := anchors[row]
		return anchor.byteOffset > target.byteOffset || anchor.byteOffset == target.byteOffset && anchor.tabCell > target.tabCell
	})
	return max(0, after-1)
}

func issueDiscussionText(issue *Issue) string {
	var textBuilder strings.Builder
	fmt.Fprintf(&textBuilder, "%s\n\n", issue.Plan.Goal)
	if len(issue.Comments) == 0 {
		textBuilder.WriteString("No comments yet")
	}
	for _, note := range issue.Comments {
		if title := issueTicketTitle(issue, note.Ticket); title != "" {
			fmt.Fprintf(&textBuilder, "%s\n", title)
		}
		fmt.Fprintf(&textBuilder, "%s\n\n", note.Text)
		if note.Delivery != nil {
			fmt.Fprintf(&textBuilder, "%s\n\n", note.Delivery.label())
			if note.Delivery.Reply != "" {
				fmt.Fprintf(&textBuilder, "Task Agent reply\n%s\n\n", note.Delivery.Reply)
			}
		}
	}
	return textBuilder.String()
}

func issueTicketTitle(issue *Issue, id string) string {
	for _, ticket := range issue.Plan.Tickets {
		if ticket.ID == id {
			return ticket.Title
		}
	}
	return ""
}

func issueDiscussionEntries(issue *Issue, rows int) []Discussion {
	first := max(0, len(issue.Comments)-rows)
	entries := make([]Discussion, 0, len(issue.Comments)-first+1)
	if first == 0 {
		entries = append(entries, Discussion{Text: issue.Plan.Goal})
	}
	if len(issue.Comments) == 0 {
		entries = append(entries, Discussion{Text: "No comments yet"})
	}
	for _, note := range issue.Comments[first:] {
		entries = append(entries, Discussion{Role: issueTicketTitle(issue, note.Ticket), Text: note.Text})
		if message := note.Delivery; message != nil {
			entries = append(entries, Discussion{Text: message.label()})
			if message.Reply != "" {
				entries = append(entries, Discussion{Role: "Task Agent reply", Text: message.Reply})
			}
		}
	}
	return entries
}

func (message issueMessage) label() string {
	switch message.Status {
	case issueQueued:
		return "Saved · waiting to send"
	case issueSending:
		return "Sending · awaiting Codex confirmation"
	case issueCheck:
		return "Delivery unconfirmed · check"
	case issueReceived:
		return "Codex received"
	case issueReplyCheck:
		return "Codex received · reply needs check"
	case issueRejected:
		return "Delivery failed · " + message.Reason
	default:
		return "Saved only · " + message.Reason
	}
}
