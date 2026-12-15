package workspace

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestDeskDetailLayoutMatchesFreshPaint(t *testing.T) {
	a := deskAppearance{layout: &deskDetailLayout{}}
	var previous, reference deskRenderer
	ds := []deskDetail{
		{text: "Digest alpha\nTests all passed\n", patch: "diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1 +1,2 @@\n--- before\n+++ after\n+" + strings.Repeat("界\t👩‍💻e\u0301", 32) + "\x1b[35m\u202e\x1b]0;title\x07\r\n" + strings.Repeat("+End\n", 50)},
		{text: "Digest beta\nTests all failed\n", patch: "- gone\n+next\n"},
		{text: "\t👩‍💻\x1b]8;banner\x07\x00\u202e\r\n" + strings.Repeat("1️⃣", 44)},
	}
	tests := 0
	for _, d := range ds {
		for _, width := range []int{80, 40, 22, 120, 40, 80} {
			for _, color := range []bool{true, false, true} {
				a.color = color
				for _, offset := range []int{0, 1, 2, 5, 29, 7, 0} {
					a.pending = offset
					fresh := deskAppearance{color: color, pending: offset}
					cached := d.lines(width-1, a)
					want := d.lines(width-1, fresh)
					if !slices.Equal(cached, want) {
						t.Fatalf("layout differs at %d/%v", width, color)
					}
					if &cached[0] != &d.lines(width-1, a)[0] {
						t.Fatal("no retained layout")
					}
					render := func(x deskAppearance) string {
						return x.renderDesk(State{Repository: "repo"}, nil, nil, width, 20, 3, 0, offset, d, "", nil)
					}
					var old, current strings.Builder
					if err := previous.paint(&current, render(a), width, 20); err != nil {
						t.Fatal(err)
					}
					if err := reference.paint(&old, render(fresh), width, 20); err != nil {
						t.Fatal(err)
					}
					if old.String() != current.String() {
						t.Fatalf("different paint at %d/%v", width, color)
					}
					if strings.Contains(current.String(), "\x1b]") || strings.Contains(current.String(), "\x1b[35m") || strings.Contains(current.String(), "\u202e") {
						t.Fatal("untrusted control reached terminal")
					}
					tests++
				}
			}
		}
	}
	for i, d := range []deskDetail{{text: strings.Repeat("x", 1<<20+1)}, {patch: strings.Repeat("+z\n", 32768)}} {
		got, expected := d.lines(79, a), d.lines(79, deskAppearance{color: a.color})
		if a.layout.rows != nil || !slices.Equal(got, expected) {
			t.Fatal("cache cap dropped lines", i)
		}
	}
	t.Logf("equal output for %d transitions, source/width/color/pending/scroll and untrusted controls, full uncached rows retained beyond both cache caps", tests)
}

func BenchmarkDeskDetailScroll(b *testing.B) {
	for _, n := range []int{100, 2000, 8000} {
		var patch strings.Builder
		patch.WriteString("diff --git a/alpha b/alpha\n@@ -1 +1,10000 @@\n")
		for i := 0; i < n; i++ {
			fmt.Fprintf(&patch, "+%06d This is line 中文 e\u0301 of an inspection log\n", i)
		}
		d := deskDetail{text: "verified SHA\nreports\n", patch: patch.String()}
		for _, cache := range []bool{false, true} {
			a := deskAppearance{color: true}
			if cache {
				a.layout = &deskDetailLayout{}
			}
			const w, h = 80, 24
			var r deskRenderer
			d.lines(w-1, a)
			b.Run(fmt.Sprintf("n=%d/cache=%v", n, cache), func(b *testing.B) {
				b.ReportAllocs()
				i := 0
				for b.Loop() {
					i = min(len(d.lines(w-1, a))-1, 1-i)
					screen := a.renderDeskPage(State{Repository: "project"}, nil, nil, w, h, 3, 0, i, d, "", "#1 Delivery", "↑↓ Read  a Accept  q Back", nil)
					var out strings.Builder
					if err := r.paint(&out, screen, w, h); err != nil || out.Len() == 0 {
						b.Fatal("no paint", err)
					}
				}
			})
		}
	}
}
