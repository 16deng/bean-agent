package workspace

import (
	"encoding/json"
	"fmt"
	"strings"
)

type issueDiscussionView struct {
	number    int
	plan      bool
	historyAt int
	planAt    int
}

func (v *issueDiscussionView) scroll(delta, lines int) {
	if v.plan {
		v.planAt = max(0, min(lines-1, v.planAt+delta))
	} else {
		v.historyAt = max(0, min(lines-1, v.historyAt+delta))
	}
}

func (v *issueDiscussionView) show(issue *Issue) (text string, offset int, heading, footer string) {
	if v.plan {
		data, _ := json.MarshalIndent(issue, "", "  ")
		return fmt.Sprintf("SHA256 %s\n\n%s", issue.Digest, data), v.planAt,
			fmt.Sprintf("#%d Plan", issue.Number), "↑↓ Scroll  q Discussion  m Main"
	}
	return issueDiscussionText(issue), v.historyAt, fmt.Sprintf("#%d Issue discussion", issue.Number), "i Write  ↑↓  p Plan  m Main  q Back"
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
	}
	return entries
}
