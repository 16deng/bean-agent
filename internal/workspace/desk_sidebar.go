package workspace

import (
	"fmt"
	"strings"
)

const (
	deskSidebarMinColumns   = 100
	deskSidebarSpace        = 28
	deskSidebarGutter       = " │ "
	deskSidebarColumns      = deskSidebarSpace - 3
	deskToggleConversations = -1
)

func deskSidebar(issues []Issue, active *Issue, page, height int) []string {
	lines := []string{"Conversations", deskSidebarLabel("Main conversation", page == 0)}
	if active != nil {
		lines = append(lines, deskSidebarIssue(*active, true))
	}
	for index := len(issues) - 1; index >= 0 && len(lines) < height-2; index-- {
		issue := &issues[index]
		if active == nil || issue.Number != active.Number {
			lines = append(lines, deskSidebarIssue(*issue, false))
		}
	}
	return append(lines, deskSidebarLabel("Inbox", page == 3), "Ctrl+P Menu")
}

func deskSidebarIssue(issue Issue, active bool) string {
	goal := strings.Join(strings.Fields(viewerDisplayText(issue.Plan.Goal)), " ")
	return deskSidebarLabel(fmt.Sprintf("#%d  %s", issue.Number, goal), active)
}

func deskSidebarLabel(label string, active bool) string {
	if active {
		return "› " + label
	}
	return "  " + label
}

func withDeskSidebar(screen string, sidebar []string, contentColumns, height int) string {
	body, cursor := splitDeskCursor(screen)
	lines := strings.Split(body, "\n")
	lines = lines[:min(len(lines), height)]
	if cursor.row == 0 {
		_, cells := fitDeskLine(lines[len(lines)-1], contentColumns-1)
		cursor = deskCursor{len(lines), cells + 1}
	}

	total := min(max(len(lines), len(sidebar)), height)
	combined := make([]string, total)
	for index := range combined {
		var label, content string
		if index < len(sidebar) {
			label = deskLine(sidebar[index], deskSidebarColumns+1)
		}
		if index < len(lines) {
			content, _ = fitDeskLine(lines[index], contentColumns-1)
		}
		label, cells := fitDeskLine(label, deskSidebarColumns)
		combined[index] = label + strings.Repeat(" ", deskSidebarColumns-cells) + deskSidebarGutter + content
	}
	return strings.Join(combined, "\n") + fmt.Sprintf("\x1b[%d;%dH", cursor.row, deskSidebarSpace+min(cursor.column, contentColumns))
}
