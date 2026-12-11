package workspace

import (
	"strings"
	"unicode"

	"github.com/rivo/uniseg"
)

func detailLines(value string, columns int) []string {
	columns = max(1, columns)
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\t', '\u200c', '\u200d':
			return r
		}
		// Keep joiners for grapheme rendering and neutralize terminal and bidi controls.
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, value)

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
	clusters := uniseg.NewGraphemes(value)
	for clusters.Next() {
		text := clusters.Str()
		switch text {
		case "\n":
			flush()
			textColumn = 0
		case "\t":
			for range 4 - textColumn%4 {
				put(" ", 1)
			}
		default:
			put(text, clusters.Width())
		}
	}
	return append(lines, line.String())
}
