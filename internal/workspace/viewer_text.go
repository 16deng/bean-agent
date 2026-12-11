package workspace

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"
)

var viewerEmojiFlag = regexp.MustCompile(`🏴[\x{E0030}-\x{E0039}\x{E0061}-\x{E007A}]+\x{E007F}`)

func detailLines(value string, columns int) []string {
	columns = max(1, columns)
	value = viewerDisplayText(strings.ReplaceAll(value, "\r\n", "\n"))

	var lines []string
	var line strings.Builder
	used, textColumn := 0, 0
	flush := func() {
		lines = append(lines, line.String())
		line.Reset()
		used = 0
	}
	put := func(text string, cells int) {
		if cells > columns {
			text, cells = "?", 1
		}
		if used+cells > columns {
			flush()
		}
		if cells == 0 && used == 0 {
			// Give a leading combining mark a visible base in this row.
			text, cells = "◌"+text, 1
		}
		line.WriteString(text)
		used += cells
		textColumn += cells
	}
	state := -1
	for len(value) > 0 {
		text, rest, cells, next := uniseg.FirstGraphemeClusterInString(value, state)
		value, state = rest, next
		switch text {
		case "\n":
			flush()
			textColumn = 0
		case "\t":
			for range 4 - textColumn%4 {
				put(" ", 1)
			}
		default:
			put(text, viewerClusterWidth(text, cells))
		}
	}
	return append(lines, line.String())
}

func viewerClusterWidth(text string, cells int) int {
	// Emoji presentation of ASCII keycap bases uses two terminal cells.
	if cells == 1 && len(text) > 1 && strings.ContainsRune("0123456789#*", rune(text[0])) &&
		(strings.HasPrefix(text[1:], "\ufe0f") || strings.HasPrefix(text[1:], "\u20e3")) {
		return 2
	}
	return cells
}

func viewerDisplayText(value string) string {
	var text strings.Builder
	for flag := viewerEmojiFlag.FindStringIndex(value); flag != nil; flag = viewerEmojiFlag.FindStringIndex(value) {
		text.WriteString(strings.Map(viewerDisplayRune, value[:flag[0]]))
		text.WriteString(value[flag[0]:flag[1]])
		value = value[flag[1]:]
	}
	tail := strings.Map(viewerDisplayRune, value)
	if text.Len() == 0 {
		return tail
	}
	text.WriteString(tail)
	return text.String()
}

func viewerDisplayRune(r rune) rune {
	switch r {
	case '\n', '\t', '\u200c', '\u200d':
		return r
	}
	// Keep joiners for grapheme rendering and neutralize terminal and bidi controls.
	if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
		return ' '
	}
	return r
}
