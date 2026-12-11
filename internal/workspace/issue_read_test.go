package workspace

import (
	"strings"
	"testing"
)

func TestIssueReadCursorsMergeAndCheckHistoryBoundary(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	first := Issue{Number: 1, Comments: []Comment{{Text: "first"}}}
	second := Issue{Number: 2, Comments: []Comment{{Text: "second"}}}
	if err := atomicJSON(s.Dir, s.statePath(), State{Version: 1, Issues: []Issue{first, second}}); err != nil {
		t.Fatal(err)
	}
	reads, err := s.readIssueReads()
	if err != nil || reads.unread(&first) != 1 || reads.unread(&second) != 1 {
		t.Fatalf("legacy Issue histories should remain unread: %v, %v", reads, err)
	}

	errs := make(chan error, 2)
	for _, issue := range []*Issue{&first, &second} {
		go func() {
			errs <- s.recordIssueRead(issue)
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	reads, err = s.readIssueReads()
	if err != nil || reads.unread(&first) != 0 || reads.unread(&second) != 0 {
		t.Fatalf("lost a concurrent read cursor: %v, %v", reads, err)
	}

	first.Comments = append(first.Comments, Comment{Text: "arrived during paint"})
	if got := reads.unread(&first); got != 1 {
		t.Fatalf("new comment should stay unread, got %d", got)
	}
	first.Comments = []Comment{{Text: "restored unrelated comment"}}
	if got := reads.unread(&first); got != 1 {
		t.Fatalf("replaced comment inherited read status, got %d unread", got)
	}
}

func TestIssueReadDoesNotRegressOrRecordReplacedHistory(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	first, second, third := Comment{Text: "first"}, Comment{Text: "second"}, Comment{Text: "third"}
	older := Issue{Number: 1, Comments: []Comment{first}}
	newer := Issue{Number: 1, Comments: []Comment{first, second}}
	state := State{Version: 1, Issues: []Issue{newer}}
	if err := atomicJSON(s.Dir, s.statePath(), state); err != nil {
		t.Fatal(err)
	}
	composer, err := s.openDiscussionComposer(1)
	if err != nil {
		t.Fatal(err)
	}
	defer composer.unlock()
	for _, shown := range []*Issue{&newer, &older} {
		if err := s.recordIssueRead(shown); err != nil {
			t.Fatal(err)
		}
	}
	reads, err := s.readIssueReads()
	if err != nil || reads[1].Count != 2 {
		t.Fatalf("older view moved the cursor backward: %v, %v", reads, err)
	}

	stale := Issue{Number: 1, Comments: []Comment{first, second, third}}
	state.Issues[0].Comments = []Comment{{Text: "replacement"}, second, third}
	if err := atomicJSON(s.Dir, s.statePath(), state); err != nil {
		t.Fatal(err)
	}
	if err := s.recordIssueRead(&stale); err != nil {
		t.Fatal(err)
	}
	reads, err = s.readIssueReads()
	if err != nil || reads[1].Count != 2 {
		t.Fatalf("stale view marked a changed prefix as read: %v, %v", reads, err)
	}
	if err := s.recordIssueRead(&state.Issues[0]); err != nil {
		t.Fatal(err)
	}
	reads, err = s.readIssueReads()
	if err != nil || reads.unread(&state.Issues[0]) != 0 {
		t.Fatalf("current view did not clear the latest comment: %v, %v", reads, err)
	}
}

func TestIssueUnreadKeepsTaskTitleVisibleInNarrowList(t *testing.T) {
	issue := Issue{
		Number: 9876, Phase: "awaiting_acceptance", Comments: make([]Comment, 11),
		Plan: Plan{Proposal: Proposal{Goal: "Fix the report"}},
	}
	st := State{Issues: []Issue{issue}}
	rows := (Store{}).rows(st, &issue, 1, nil)
	screen := renderDesk(st, &issue, rows, 40, 20, 1, 0, 0, "", "", nil)
	if !strings.Contains(screen, "#9876  to accept  [11 unread]  Fix") {
		t.Fatalf("missing Issue title or status at 40 columns:\n%s", screen)
	}
}

func TestIssueReadRequiresCommentBodyRatherThanTicketTitle(t *testing.T) {
	composer := discussionComposer{issue: 1, history: discussionHistoryView{issuePreview: true}}
	issue := Issue{Number: 1,
		Plan:     Plan{Proposal: Proposal{Tickets: []Ticket{{ID: "fixture", Title: "Visible ticket title"}}}},
		Comments: []Comment{{Ticket: "fixture", Text: " \t\n\u200d"}},
	}
	screen, visible := composer.renderIssue(&issue, 40, 20, "")
	if visible || !strings.Contains(screen, "Visible ticket title") {
		t.Fatalf("ticket title counted as the comment body: visible=%v, screen=%q", visible, screen)
	}
}
