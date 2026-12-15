package workspace

import (
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/rivo/uniseg"
)

var deskSGR = regexp.MustCompile(`^\x1b\[[0-9:;]*m`)

type deskCursor struct{ row, column int }

type deskRenderer struct {
	text            string
	rows            []string
	cursor          deskCursor
	columns, height int
}

func (r *deskRenderer) paint(out io.Writer, screen string, columns, height int) error {
	full := r.rows == nil || columns != r.columns || height != r.height
	if !full && screen == r.text {
		return nil
	}

	body, cursor := splitDeskCursor(screen)
	maxRows, maxColumns := height, columns
	if maxRows <= 0 {
		maxRows = 8
	}
	if maxColumns <= 0 {
		maxColumns = 12
	}
	rows := strings.Split(body, "\n")
	rows = rows[:min(len(rows), maxRows)]
	var lineWidth int
	for index, line := range rows {
		rows[index], lineWidth = fitDeskLine(line, maxColumns-1)
	}
	if cursor.row == 0 {
		cursor = deskCursor{len(rows), lineWidth + 1}
	}
	cursor.row = min(cursor.row, maxRows)
	cursor.column = min(cursor.column, maxColumns)

	var changes strings.Builder
	previous := r.rows
	if full {
		changes.WriteString("\x1b[H\x1b[2J")
		previous = nil
	}
	for index := range max(len(previous), len(rows)) {
		var old, line string
		if index < len(previous) {
			old = previous[index]
		}
		if index < len(rows) {
			line = rows[index]
		}
		if old == line {
			continue
		}
		fmt.Fprintf(&changes, "\x1b[%d;1H%s", index+1, line)
		if !full {
			changes.WriteString("\x1b[K")
		}
	}
	if changes.Len() != 0 || cursor != r.cursor {
		fmt.Fprintf(&changes, "\x1b[%d;%dH", cursor.row, cursor.column)
		if _, err := io.WriteString(out, changes.String()); err != nil {
			return err
		}
	}
	*r = deskRenderer{text: screen, rows: rows, cursor: cursor, columns: columns, height: height}
	return nil
}

// The composer appends a cursor position to its display text. Keep it out of
// row comparisons so cursor movement alone can leave all terminal cells intact.
func splitDeskCursor(screen string) (string, deskCursor) {
	start := strings.LastIndex(screen, "\x1b[")
	if start < 0 {
		return screen, deskCursor{}
	}
	position, complete := strings.CutSuffix(screen[start+2:], "H")
	row, column, pair := strings.Cut(position, ";")
	y, rowErr := strconv.Atoi(row)
	x, columnErr := strconv.Atoi(column)
	if !complete || !pair || rowErr != nil || columnErr != nil || x < 1 || y < 1 {
		return screen, deskCursor{}
	}
	return screen[:start], deskCursor{y, x}
}

// Keep the last terminal column free to avoid automatic wrapping and scrolling.
func fitDeskLine(line string, columns int) (string, int) {
	if columns <= 0 {
		return "", 0
	}
	remaining, state := line, -1
	used := 0
	styled := false
	for remaining != "" {
		if remaining[0] == '\x1b' {
			if sequence := deskSGR.FindString(remaining); sequence != "" {
				styled = sequence != deskReset
				remaining, state = remaining[len(sequence):], -1
				continue
			}
		}
		cluster, rest, cells, next := uniseg.FirstGraphemeClusterInString(remaining, state)
		cells = viewerClusterWidth(cluster, cells)
		if used+cells > columns {
			break
		}
		used += cells
		remaining, state = rest, next
	}
	visible := line[:len(line)-len(remaining)]
	if styled {
		visible += deskReset
	}
	return visible, used
}
