package workspace

import (
	"strings"
	"testing"
)

func TestDeskFooterKeepsKeyHintsAtNarrowWidth(t *testing.T) {
	st := State{Repository: "repo", Issues: []Issue{{Number: 2, Plan: Plan{Proposal: Proposal{Goal: "Footer"}}}}}
	narrow := (deskAppearance{}).renderDesk(st, nil, nil, 40, 20, 0, 0, 0, deskDetail{}, "", nil)
	for _, hint := range []string{"↑↓ Navigate", "Enter Open", "Tab Switch"} {
		if !strings.Contains(narrow, hint) {
			t.Errorf("40-column footer dropped %q:/n%s", hint, narrow)
		}
	}
	wide := (deskAppearance{}).renderDesk(st, nil, nil, 80, 24, 0, 0, 0, deskDetail{}, "", nil)
	for _, hint := range []string{"↑↓ Navigate", "Enter Open", "Ctrl+N Next", "Tab Switch", "q Back"} {
		if !strings.Contains(wide, hint) {
			t.Errorf("80-column footer dropped %q:/n%s", hint, wide)
		}
	}

	issue := &st.Issues[0]
	for _, width := range []int{40, 55} {
		got := (&discussionComposer{issue: 2}).renderIssue(issue, width, 20, "", "")
		for _, hint := range []string{"Enter Save", "Ctrl+S Send to active Agent", "Ctrl+G Browse", "Ctrl+J Newline", "Tab Indent"} {
			if !strings.Contains(got, hint) {
				t.Errorf("%d-column issue footer dropped %q:/n%s", width, hint, got)
			}
		}
	}
	broad := (&discussionComposer{issue: 2}).renderIssue(issue, 80, 24, "", "")
	if !strings.Contains(broad, "Ctrl+N Next") {
		t.Errorf("80-column issue footer dropped Ctrl+N Next:/n%s", broad)
	}
}
