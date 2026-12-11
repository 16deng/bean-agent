package workspace

import "testing"

func TestIssueReadCursorsMergeAndCheckHistoryBoundary(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	first := Issue{Number: 1, Comments: []Comment{{Text: "first"}}}
	second := Issue{Number: 2, Comments: []Comment{{Text: "second"}}}
	reads, err := s.readIssueReads()
	if err != nil || reads.unread(&first) != 1 || reads.unread(&second) != 1 {
		t.Fatalf("legacy Issue histories should remain unread: %v, %v", reads, err)
	}

	errs := make(chan error, 2)
	for _, issue := range []*Issue{&first, &second} {
		go func() {
			errs <- s.recordIssueRead(issue.Number, issueReadCursor{Count: 1, Last: digest(issue.Comments[0])})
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
