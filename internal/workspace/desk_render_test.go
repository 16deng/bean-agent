package workspace

import (
	"strings"
	"testing"
)

func TestDeskRendererRepaintsOnlyChangedRows(t *testing.T) {
	var renderer deskRenderer
	const screen = "Title\nStatus with old details\nFooter"
	const initial = "\x1b[H\x1b[2J\x1b[1;1HTitle\x1b[2;1HStatus with old details\x1b[3;1HFooter\x1b[3;7H"
	const short = "Title\nReady\nFooter"
	const shorter = "Title\nReady"
	const resized = "\x1b[H\x1b[2J\x1b[1;1HTitle\x1b[2;1HReady\x1b[2;6H"
	for _, step := range []struct {
		name            string
		screen          string
		columns, height int
		want            string
	}{
		{"initial screen", screen, 80, 20, initial},
		{"unchanged screen", screen, 80, 20, ""},
		{"shorter row", short, 80, 20, "\x1b[2;1HReady\x1b[K\x1b[3;7H"},
		{"removed row", shorter, 80, 20, "\x1b[3;1H\x1b[K\x1b[2;6H"},
		{"column resize with unchanged rows", shorter, 40, 20, resized},
		{"height resize with unchanged rows", shorter, 40, 22, resized},
	} {
		t.Run(step.name, func(t *testing.T) {
			assertDeskPaint(t, &renderer, step.screen, step.columns, step.height, step.want)
		})
	}
	renderer = deskRenderer{}
	assertDeskPaint(t, &renderer, shorter, 40, 22, resized)
}

func TestDeskRendererKeepsUnicodeAndComposerCursor(t *testing.T) {
	var renderer deskRenderer
	const screen = "Title\nHelp\n> 中e\u03011️⃣"
	assertDeskPaint(t, &renderer, screen+"\x1b[3;8H", 8, 4,
		"\x1b[H\x1b[2J\x1b[1;1HTitle\x1b[2;1HHelp\x1b[3;1H> 中e\u03011️⃣\x1b[3;8H")
	assertDeskPaint(t, &renderer, screen+"\x1b[3;5H", 8, 4, "\x1b[3;5H")
	assertDeskPaint(t, &renderer, screen+"\x1b[3;8H", 7, 4,
		"\x1b[H\x1b[2J\x1b[1;1HTitle\x1b[2;1HHelp\x1b[3;1H> 中e\u0301\x1b[3;7H")
	assertDeskPaint(t, &renderer, screen+"\x1b[3;8H", 7, 2,
		"\x1b[H\x1b[2J\x1b[1;1HTitle\x1b[2;1HHelp\x1b[2;7H")
}

func TestDeskRendererFitsStyledRowsAndKeepsComposerCursor(t *testing.T) {
	var renderer deskRenderer
	const input = "\x1b[1;36m中e\u0301中文\x1b[0m\nPlain\n\x1b[2;2H"
	const want = "\x1b[H\x1b[2J\x1b[1;1H\x1b[1;36m中e\u0301\x1b[0m\x1b[2;1HPlai\x1b[2;2H"
	assertDeskPaint(t, &renderer, input, 5, 3, want)
	fitted, cells := fitDeskLine("\x1b[31m中文\x1b[0m", 4)
	if fitted != "\x1b[31m中文\x1b[0m" || cells != 4 {
		t.Fatalf("fitted line is %q with %d cells", fitted, cells)
	}
}

func TestDeskDiffStylesOnlySanitizedPatchRows(t *testing.T) {
	detail := deskDetail{
		text: "+ This is a delivery note, not a patch.\n",
		patch: "diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1 +1,2 @@\n--- old\n+++ new\n+" +
			strings.Repeat("中", 45) + "\x1b[35m\x1b]0;title\x07\ndiff --git a/b b/b\n--- a/b\n+++ b/b\n",
	}
	for _, width := range []int{39, 79} {
		colored := detail.lines(width, deskAppearance{color: true})
		plain := detail.lines(width, deskAppearance{})
		for index, code := range []string{"1", "1", "1", "36", "31", "32", "32", "32"} {
			row := index + 2 // Skip the delivery note and the separator.
			if !strings.HasPrefix(colored[row], "\x1b["+code+"m") || !strings.HasSuffix(colored[row], deskReset) {
				t.Fatalf("%d cells, style %s missing at row %d: %q", width, code, row, colored[row])
			}
		}
		for _, line := range []string{"diff --git a/b b/b", "--- a/b", "+++ b/b"} {
			if !strings.Contains(strings.Join(colored, "\n"), "\x1b[1m"+line+deskReset) {
				t.Fatalf("second file header lost its style: %q", line)
			}
		}
		if colored[0] != plain[0] {
			t.Fatalf("delivery note was styled: %q", colored[0])
		}
		for _, line := range plain {
			fitted, _ := fitDeskLine(line, width)
			if strings.ContainsRune(line, '\x1b') || fitted != line {
				t.Fatalf("invalid %d-cell row %q", width, line)
			}
		}
		for _, line := range colored {
			if strings.Contains(line, "\x1b[35m") || strings.Contains(line, "\x1b]") {
				t.Fatalf("untrusted control escaped into the frame: %q", line)
			}
		}
	}
}

func TestDeskPlanDistinguishesCommasInWritePaths(t *testing.T) {
	i := Issue{Plan: Plan{Proposal: Proposal{Tickets: []Ticket{
		{ID: "one", Write: []string{"dir/a, dir/b"}},
		{ID: "two", Write: []string{"dir/a", "dir/b"}},
	}}}}
	text := deskPlanText(i)
	if !strings.Contains(text, "Write: \"dir/a, dir/b\"\n") ||
		!strings.Contains(text, "Write: \"dir/a\", \"dir/b\"\n") {
		t.Fatalf("plan summary has an ambiguous write list:\n%s", text)
	}
}

func TestDeskDraftLayoutWrapsKeycaps(t *testing.T) {
	const keycap = "1️⃣"
	text := strings.Repeat(keycap, 5)
	rows, row, column := layoutDiscussionDraft(discussionDraft{Text: text, Cursor: len(text)}, 9)
	if strings.Join(rows, "\n") != strings.Repeat(keycap, 4)+"\n"+keycap || row != 1 || column != 2 {
		t.Fatalf("layout produced %q with cursor (%d, %d)", rows, row, column)
	}
}

func assertDeskPaint(t *testing.T, renderer *deskRenderer, screen string, columns, height int, want string) {
	t.Helper()
	var out strings.Builder
	if err := renderer.paint(&out, screen, columns, height); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != want {
		t.Fatalf("paint wrote %q, want %q", got, want)
	}
}
