package workspace

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"
)

const maxDiscussionBytes = 8192

type discussionDraft struct {
	Text      string `json:"text"`
	Cursor    int    `json:"cursor"`
	MessageID string `json:"message_id,omitempty"`
}

type discussionComposer struct {
	draft, saved discussionDraft
	history      discussionHistoryView
	dir, path    string
	issue        int
	unlock       func()
}

func (s Store) openDiscussionComposer(issue int) (result *discussionComposer, err error) {
	name := "discussion-draft"
	if issue != 0 {
		name = fmt.Sprintf("issue-%d-draft", issue)
	}
	unlock, err := lock(filepath.Join(s.Dir, name+".lock"), true)
	if err != nil {
		return nil, fmt.Errorf("open discussion draft: %w", err)
	}
	defer func() {
		if result == nil {
			unlock()
		}
	}()
	c := &discussionComposer{dir: s.Dir, path: filepath.Join(s.Dir, name+".json"), issue: issue, unlock: unlock}
	info, err := os.Lstat(c.path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 64<<10 {
		return nil, errors.New("discussion draft must be a small private file")
	}
	if err := readJSON(c.path, &c.draft); err != nil {
		return nil, err
	}
	d := c.draft
	if len(d.Text) > maxDiscussionBytes || !validDiscussionText(d.Text) || d.Cursor < 0 ||
		d.Cursor > len(d.Text) || draftBoundary(d.Text, d.Cursor) != d.Cursor ||
		len(d.MessageID) > 128 {
		return nil, errors.New("invalid discussion draft")
	}
	c.saved = c.draft
	if d.MessageID != "" {
		state, err := s.read()
		if err != nil {
			return nil, err
		}
		if state.receivedDiscussion(d.MessageID) {
			c.draft = discussionDraft{}
			if err := c.checkpoint(); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

func (c *discussionComposer) checkpoint() error {
	if c.draft == c.saved {
		return nil
	}
	if err := atomicJSON(c.dir, c.path, c.draft); err != nil {
		return fmt.Errorf("save discussion draft: %w", err)
	}
	c.saved = c.draft
	return nil
}

func (c *discussionComposer) close() error {
	defer c.unlock()
	return c.checkpoint()
}

func (c *discussionComposer) prepareSend() error {
	if strings.TrimSpace(c.draft.Text) == "" {
		return errors.New("Enter a message")
	}
	if c.draft.MessageID == "" {
		c.draft.MessageID = rand.Text()
	}
	return c.checkpoint()
}

func draftBoundary(text string, pos int) int {
	if pos <= 0 {
		return 0
	}
	it := uniseg.NewGraphemes(text)
	for it.Next() {
		_, end := it.Positions()
		if end >= pos {
			return end
		}
	}
	return len(text)
}

func previousDraftBoundary(text string, pos int) int {
	var start int
	it := uniseg.NewGraphemes(text)
	for it.Next() {
		left, right := it.Positions()
		if right >= pos {
			return left
		}
		start = right
	}
	return start
}

func (c *discussionComposer) edit(key deskKey) string {
	d := &c.draft
	var insert string
	from, to := d.Cursor, d.Cursor
	switch key.value {
	case deskLeft:
		d.Cursor = previousDraftBoundary(d.Text, d.Cursor)
		return ""
	case deskRight:
		d.Cursor = draftBoundary(d.Text, d.Cursor+1)
		return ""
	case deskHome:
		d.Cursor = strings.LastIndexByte(d.Text[:d.Cursor], '\n') + 1
		return ""
	case deskEnd:
		lineEnd := strings.IndexByte(d.Text[d.Cursor:], '\n')
		if lineEnd < 0 {
			d.Cursor = len(d.Text)
		} else {
			d.Cursor += lineEnd
		}
		return ""
	case '\x08', '\x7f':
		from = previousDraftBoundary(d.Text, d.Cursor)
	case deskDelete:
		to = draftBoundary(d.Text, d.Cursor+1)
	case '\n':
		insert = "\n"
	case '\t':
		insert = "\t"
	case deskPaste:
		if key.notice != "" {
			return key.notice
		}
		insert = key.paste
	default:
		if key.value > 0 && !unicode.IsControl(key.value) {
			insert = string(key.value)
		}
	}
	if insert == "" && from == to {
		return key.notice
	}
	if len(d.Text)-(to-from)+len(insert) > maxDiscussionBytes {
		return "Draft is limited to 8192 UTF-8 bytes"
	}
	d.Text = d.Text[:from] + insert + d.Text[to:]
	d.Cursor = draftBoundary(d.Text, from+len(insert))
	d.MessageID = ""
	return ""
}

func renderDiscussionComposer(d discussionDraft, main string, history []string, width, height int, notice string, reply []string, rollup string) string {
	width, height = max(12, width), max(8, height)
	lines, row, col := layoutDiscussionDraft(d, width-3)
	visible := min(4, max(1, (height-5-len(reply))/2))
	start := max(0, row-visible+1)
	input := lines[start:min(len(lines), start+visible)]
	screen := []string{"Discussion", deskLine("Talk to "+main, width)}
	if rollup != "" {
		screen = append(screen, rollup)
	}
	historySize := max(0, height-len(screen)-len(input)-len(reply)-3)
	screen = append(screen, history[max(0, len(history)-historySize):]...)
	for _, line := range reply {
		screen = append(screen, deskLine(line, width))
	}
	if notice != "" {
		screen = append(screen, deskLine(notice, width))
	}
	for len(screen) < height-len(input)-2 {
		screen = append(screen, "")
	}
	cursorRow := len(screen) + row - start + 1
	for _, line := range input {
		screen = append(screen, "> "+line)
	}
	footer := "Tab Switch  Ctrl+G Browse  Ctrl+P Menu"
	if width >= 52 {
		footer = "Tab Switch  Ctrl+G Browse  Ctrl+N Next  Ctrl+P Menu"
	}
	screen = append(screen, deskLine("Enter Send  Ctrl+J Newline", width), deskLine(footer, width))
	return strings.Join(screen, "\n") + fmt.Sprintf("\x1b[%d;%dH", cursorRow, 3+col)
}

func (c *discussionComposer) renderIssue(issue *Issue, width, height int, notice, rollup string) string {
	width, height = max(12, width), max(8, height)
	lines, row, col := layoutDiscussionDraft(c.draft, width-3)
	visible := min(4, max(1, (height-5)/2))
	start := max(0, row-visible+1)
	input := lines[start:min(len(lines), start+visible)]
	screen := []string{fmt.Sprintf("#%d Issue message  Ctrl+P Menu", c.issue)}
	if rollup != "" {
		screen = append(screen, rollup)
	}
	if issue == nil {
		screen = append(screen, deskLine("Issue is unavailable", width))
	} else {
		history := c.history.recentLines(issueDiscussionEntries(issue, height), width-1, height)
		historySize := max(0, height-len(screen)-len(input)-3)
		screen = append(screen, history[max(0, len(history)-historySize):]...)
	}
	if notice != "" {
		screen = append(screen, deskLine(notice, width))
	}
	for len(screen) < height-len(input)-2 {
		screen = append(screen, "")
	}
	cursorRow := len(screen) + row - start + 1
	for _, line := range input {
		screen = append(screen, "> "+line)
	}
	footer := "Ctrl+G Browse Ctrl+J Newline Tab Indent"
	if width >= 55 {
		footer = "Tab Indent  Ctrl+G Browse  Ctrl+J Newline  Ctrl+N Next"
	}
	screen = append(screen, deskLine("Enter Save  Ctrl+S Send to active Agent", width), deskLine(footer, width))
	return strings.Join(screen, "\n") + fmt.Sprintf("\x1b[%d;%dH", cursorRow, 3+col)
}

func layoutDiscussionDraft(d discussionDraft, columns int) ([]string, int, int) {
	var lines []string
	var line strings.Builder
	used, row, col := 0, 0, 0
	advance := func() {
		lines = append(lines, line.String())
		line.Reset()
		used = 0
	}
	it := uniseg.NewGraphemes(d.Text)
	for it.Next() {
		start, _ := it.Positions()
		cluster := it.Str()
		if cluster == "\n" {
			if start == d.Cursor {
				row, col = len(lines), used
			}
			advance()
			continue
		}
		if cluster == "\t" {
			cluster = strings.Repeat(" ", 4-used%4)
		} else {
			cluster = strings.Map(func(r rune) rune {
				if unicode.Is(unicode.Cf, r) && r != '\u200c' && r != '\u200d' {
					return -1
				}
				return r
			}, cluster)
		}
		cells := viewerClusterWidth(cluster, uniseg.StringWidth(cluster))
		if used+cells > columns {
			advance()
		}
		if start == d.Cursor {
			row, col = len(lines), used
		}
		line.WriteString(cluster)
		used += cells
	}
	if d.Cursor == len(d.Text) {
		row, col = len(lines), used
	}
	return append(lines, line.String()), row, col
}
