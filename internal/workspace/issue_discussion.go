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

func (v *issueDiscussionView) show(issue *Issue) (text string, offset int, footer string) {
	if v.plan {
		data, _ := json.MarshalIndent(issue, "", "  ")
		return "Plan " + issue.Digest + "\n\n" + string(data), v.planAt, "↑↓ Scroll  q Discussion  m Main"
	}
	var textBuilder strings.Builder
	fmt.Fprintf(&textBuilder, "Issue discussion\n%s\n\n", issue.Plan.Goal)
	if len(issue.Comments) == 0 {
		textBuilder.WriteString("No comments yet")
	}
	for _, note := range issue.Comments {
		for _, ticket := range issue.Plan.Tickets {
			if note.Ticket == ticket.ID {
				fmt.Fprintf(&textBuilder, "%s\n", ticket.Title)
				break
			}
		}
		fmt.Fprintf(&textBuilder, "%s\n\n", note.Text)
	}
	return textBuilder.String(), v.historyAt, "↑↓ Scroll  p Plan  m Main  q Back"
}
