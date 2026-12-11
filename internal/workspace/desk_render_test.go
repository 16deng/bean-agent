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
