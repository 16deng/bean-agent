package workspace

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/rivo/uniseg"
)

const walesFlag = "🏴\U000E0067\U000E0062\U000E0077\U000E006C\U000E0073\U000E007F"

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
		{"keycaps at the narrow viewport boundary", strings.Repeat("1️⃣", 22), 39, []string{strings.Repeat("1️⃣", 19), strings.Repeat("1️⃣", 3)}},
		{"keycap without variation selector", "#\u20e3x", 2, []string{"#\u20e3", "x"}},
		{"subdivision flag", "a" + walesFlag + "b", 3, []string{"a" + walesFlag, "b"}},
		{"stray emoji tag is filtered", "a\U000E0067b", 3, []string{"a b"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := detailLines(test.value, test.columns); !slices.Equal(got, test.want) {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestDetailAnchorsDistinguishTabCellsAndBlankLines(t *testing.T) {
	const text = "a\tb\r\n\ne\u0301"
	var narrow, wide []detailAnchor
	layoutDetail(text, 1, &narrow)
	layoutDetail(text, 5, &wide)
	want := []detailAnchor{{0, 0}, {1, 0}, {1, 1}, {1, 2}, {2, 0}, {4, 0}, {5, 0}}
	if !slices.Equal(narrow, want) {
		t.Fatalf("narrow row anchors = %v, want %v", narrow, want)
	}
	if row := detailRowAt(wide, narrow[2]); row != 0 {
		t.Fatalf("expanded tab cell moved to row %d after widening", row)
	}
	if row := detailRowAt(narrow, narrow[2]); row != 2 {
		t.Fatalf("restored tab cell moved to row %d after narrowing", row)
	}
}

func TestWorkspaceViewerKeepsDiffReadable(t *testing.T) {
	const inboxPage = 3
	// The ANSI and bidi bytes are part of the untrusted artifact, not the frame.
	long := "+ " + strings.Repeat("中文e\u0301👩‍💻 ", 28) + "1️⃣ " + walesFlag
	detail := "# 审查结果\n\n```diff\n@@ -1 +1 @@\n- old\n" + long + "\n```\n\x1b[31m\u009b\u202e可见"
	st := State{Repository: "/fixture/演示"}
	for _, size := range [][2]int{{80, 24}, {40, 20}} {
		width, height := size[0], size[1]
		t.Run(fmt.Sprintf("%dx%d", width, height), func(t *testing.T) {
			rendered := (deskAppearance{}).renderDesk(st, nil, nil, width, height, inboxPage, 0, 0, deskDetail{text: detail}, "", nil)
			rows := strings.Split(rendered, "\n")
			if len(rows) > height {
				t.Fatalf("frame has %d rows for %d-line terminal", len(rows), height)
			}
			for _, row := range rows {
				cells := uniseg.StringWidth(strings.ReplaceAll(row, "1️⃣", "中"))
				if cells >= width || strings.ContainsFunc(row, unicode.IsControl) || strings.ContainsRune(row, '\u202e') {
					t.Fatalf("invalid %d-column row %q", width, row)
				}
			}
			for _, text := range []string{"# 审查结果", "```diff", "@@ -1 +1 @@", "- old", long, "可见"} {
				if !strings.Contains(strings.Join(rows, ""), text) {
					t.Fatalf("frame lost %q", text)
				}
			}
			scrolled := (deskAppearance{}).renderDesk(st, nil, nil, width, height, inboxPage, 0, 3, deskDetail{text: detail}, "", nil)
			if strings.Contains(scrolled, "# 审查结果") || !strings.Contains(scrolled, "@@ -1 +1 @@") {
				t.Fatalf("scroll offset did not open the requested display row: %q", scrolled)
			}
		})
	}
}
