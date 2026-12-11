package workspace

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/rivo/uniseg"
)

func TestDetailLinesUseGraphemeWidths(t *testing.T) {
	for _, test := range []struct {
		name    string
		value   string
		columns int
		want    []string
	}{
		{"combining and joined emoji", "aa👩‍💻中e\u0301", 3, []string{"aa", "👩‍💻", "中e\u0301"}},
		{"CRLF and tab stops", "\t中文\r\n+ x\t中", 6, []string{"    中", "文", "+ x 中"}},
		{"tab stop after a soft wrap", "abcde\tZ", 3, []string{"abc", "de ", "  Z"}},
		{"combining mark at start", "\u0301文", 2, []string{"◌\u0301", "文"}},
		{"very narrow display", "界x", 1, []string{"?", "x"}},
		{"paragraph breaks", "# Head\n\nbody\n", 8, []string{"# Head", "", "body", ""}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := detailLines(test.value, test.columns); !slices.Equal(got, test.want) {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestWorkspaceViewerKeepsDiffReadable(t *testing.T) {
	const inboxPage = 3
	// The ANSI and bidi bytes are part of the untrusted artifact, not the frame.
	long := "+ " + strings.Repeat("中文e\u0301👩‍💻 ", 32)
	detail := "# 审查结果\n\n```diff\n@@ -1 +1 @@\n- old\n" + long + "\n```\n\x1b[31m\u009b\u202e可见"
	st := State{Repository: "/fixture/演示"}
	for _, size := range [][2]int{{80, 24}, {40, 20}} {
		width, height := size[0], size[1]
		t.Run(fmt.Sprintf("%dx%d", width, height), func(t *testing.T) {
			rendered := renderDesk(st, nil, nil, width, height, inboxPage, 0, 0, detail, "")
			rows := strings.Split(rendered, "\n")
			if len(rows) > height {
				t.Fatalf("frame has %d rows for %d-line terminal", len(rows), height)
			}
			for _, row := range rows {
				if uniseg.StringWidth(row) >= width || strings.ContainsFunc(row, unicode.IsControl) || strings.ContainsRune(row, '\u202e') {
					t.Fatalf("invalid %d-column row %q", width, row)
				}
			}
			for _, text := range []string{"# 审查结果", "```diff", "@@ -1 +1 @@", "- old", long, "可见"} {
				if !strings.Contains(strings.Join(rows, ""), text) {
					t.Fatalf("frame lost %q", text)
				}
			}
			scrolled := renderDesk(st, nil, nil, width, height, inboxPage, 0, 3, detail, "")
			if strings.Contains(scrolled, "# 审查结果") || !strings.Contains(scrolled, "@@ -1 +1 @@") {
				t.Fatalf("scroll offset did not open the requested display row: %q", scrolled)
			}
		})
	}
}
