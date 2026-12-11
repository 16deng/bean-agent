package workspace

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// Full messages remain available in the history browser.
const maxDiscussionHistoryEntryBytes = 64 << 10

type discussionHistoryView struct {
	entries       []Discussion
	columns, rows int
	lines         []string
}

func (v *discussionHistoryView) recentLines(entries []Discussion, columns, rows int) []string {
	entries = entries[max(0, len(entries)-rows):]
	if columns == v.columns && rows == v.rows && slices.Equal(entries, v.entries) {
		return v.lines
	}

	lines := make([]string, 0, rows)
	for n := len(entries) - 1; n >= 0 && len(lines) < rows; n-- {
		message := entries[n]
		prefix := message.Role
		if prefix != "" {
			prefix += "  "
		}
		body := strings.TrimRight(message.Text, "\r\n")
		if len(body) > maxDiscussionHistoryEntryBytes {
			start := len(body) - maxDiscussionHistoryEntryBytes
			for start < len(body) && !utf8.RuneStart(body[start]) {
				start++
			}
			prefix += "…"
			body = body[start:]
		}
		wrapped := detailLines(prefix+body, columns)
		for n := len(wrapped) - 1; n >= 0 && len(lines) < rows; n-- {
			lines = append(lines, wrapped[n])
		}
	}
	slices.Reverse(lines)
	v.entries, v.columns, v.rows, v.lines = slices.Clone(entries), columns, rows, lines
	return lines
}
