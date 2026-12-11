package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
)

type issueReadCursor struct {
	Count int    `json:"count"`
	Last  string `json:"last"`
}

type issueReads map[int]issueReadCursor

func (reads issueReads) unread(issue *Issue) int {
	cursor := reads[issue.Number]
	// Verify the boundary so a restored or replaced history cannot inherit
	// read status from a different comment at the same position.
	if !cursor.matches(issue.Comments) {
		return len(issue.Comments)
	}
	return len(issue.Comments) - cursor.Count
}

func (cursor issueReadCursor) matches(comments []Comment) bool {
	return cursor.Count > 0 && cursor.Count <= len(comments) && digest(comments[cursor.Count-1]) == cursor.Last
}

func (s Store) issueReadsPath() string {
	return filepath.Join(s.Dir, "issue-reads.json")
}

func (s Store) readIssueReads() (issueReads, error) {
	reads := make(issueReads)
	if err := readJSON(s.issueReadsPath(), &reads); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read Issue unread status: %w", err)
	}
	if reads == nil {
		return nil, errors.New("invalid Issue read status")
	}
	return reads, nil
}

// A read-only viewer can coexist with the composer lease holder. Hold the
// ledger lock through validation and merge so neither view can write a cursor
// for replaced comments or move a valid cursor backward.
func (s Store) recordIssueRead(shown *Issue) error {
	count := len(shown.Comments)
	if count == 0 {
		return nil
	}
	unlockState, err := lock(filepath.Join(s.Dir, "state.lock"), false)
	if err != nil {
		return err
	}
	defer unlockState()
	state, err := s.read()
	if err != nil {
		return err
	}
	current, err := state.issue(shown.Number)
	if err != nil || len(current.Comments) < count || !slices.EqualFunc(shown.Comments, current.Comments[:count], sameReadComment) {
		return nil
	}
	path := s.issueReadsPath()
	unlock, err := lock(path+".lock", false)
	if err != nil {
		return err
	}
	defer unlock()
	reads, err := s.readIssueReads()
	if err != nil {
		return err
	}
	if saved := reads[shown.Number]; saved.Count >= count && saved.matches(current.Comments) {
		return nil
	}
	reads[shown.Number] = issueReadCursor{Count: count, Last: digest(current.Comments[count-1])}
	return atomicJSON(s.Dir, path, reads)
}

func sameReadComment(a, b Comment) bool {
	return a.Ticket == b.Ticket && a.Text == b.Text && a.At.Equal(b.At) && slices.Equal(a.Mentions, b.Mentions)
}
