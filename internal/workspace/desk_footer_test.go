package workspace

import (
	"strings"
	"testing"
)

func TestDeskFooterKeepsKeyHintsAtNarrowWidth(t *testing.T) {
	st := State{Repository: "repo", Issues: []Issue{{Number: 2, Plan: Plan{Proposal: Proposal{Goal: "Footer"}}}}}
	const narrowDesk = "↑↓ Navigate  Enter  Tab Switch  q Back"
	const wideDesk = "↑↓ Navigate  Enter Open  Ctrl+N Next  Tab Switch  q Back"
	narrow := (deskAppearance{}).renderDesk(st, nil, nil, 40, 20, 0, 0, 0, deskDetail{}, "", nil)
	if !strings.Contains(narrow, narrowDesk) || strings.Contains(narrow, "…") {
		t.Errorf("40-column footer is incomplete:/n%s", narrow)
	}
	for _, tc := range []struct {
		width int
		want  string
		extra bool
	}{
		{56, narrowDesk, false},
		{57, wideDesk, true},
		{80, wideDesk, true},
	} {
		got := (deskAppearance{}).renderDesk(st, nil, nil, tc.width, 24, 0, 0, 0, deskDetail{}, "", nil)
		if !strings.Contains(got, tc.want) || strings.Contains(got, "…") || strings.Contains(got, "Ctrl+N Next") != tc.extra {
			t.Errorf("%d-column footer mismatch:/n%s", tc.width, got)
		}
	}

	issue := &st.Issues[0]
	const narrowIssue = "Ctrl+G Browse Ctrl+J Newline Tab Indent"
	const wideIssue = "Tab Indent  Ctrl+G Browse  Ctrl+J Newline  Ctrl+N Next"
	for _, tc := range []struct {
		width int
		want  string
		extra bool
	}{
		{40, narrowIssue, false},
		{54, narrowIssue, false},
		{55, wideIssue, true},
		{80, wideIssue, true},
	} {
		got := (&discussionComposer{issue: 2}).renderIssue(issue, tc.width, 20, "", "")
		if !strings.Contains(got, tc.want) || strings.Contains(got, "…") || strings.Contains(got, "Ctrl+N Next") != tc.extra {
			t.Errorf("%d-column issue footer mismatch:/n%s", tc.width, got)
		}
	}

	const narrowDiscussion = "Tab Switch  Ctrl+G Browse  Ctrl+P Menu"
	const wideDiscussion = "Tab Switch  Ctrl+G Browse  Ctrl+N Next  Ctrl+P Menu"
	for _, tc := range []struct {
		width int
		want  string
		extra bool
	}{
		{40, narrowDiscussion, false},
		{51, narrowDiscussion, false},
		{52, wideDiscussion, true},
		{80, wideDiscussion, true},
	} {
		got := renderDiscussionComposer(discussionDraft{Text: "hello", Cursor: 5}, "lead", nil, tc.width, 20, "", nil, "")
		if !strings.Contains(got, tc.want) || strings.Contains(got, "…") || strings.Contains(got, "Ctrl+N Next") != tc.extra {
			t.Errorf("%d-column discussion footer mismatch:/n%s", tc.width, got)
		}
	}
}
