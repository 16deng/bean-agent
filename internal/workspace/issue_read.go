package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
)

type issueReadCursor struct {
	Count int    `json:"count"`
	Last  string `json:"last"`
}

type issueReads map[int]issueReadCursor

func (reads issueReads) unread(issue *Issue) int {
	cursor := reads[issue.Number]
	count := len(issue.Comments)
	// Verify the boundary so a restored or replaced history cannot inherit
	// read status from a different comment at the same position.
	if cursor.Count <= 0 || cursor.Count > count || digest(issue.Comments[cursor.Count-1]) != cursor.Last {
		return count
	}
	return count - cursor.Count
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

// The caller holds this Issue's composer lease and passes the history painted
// in that composer. The sidecar lock serializes writers for different Issues.
func (s Store) recordIssueRead(issue int, cursor issueReadCursor) error {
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
	if reads[issue] == cursor {
		return nil
	}
	reads[issue] = cursor
	return atomicJSON(s.Dir, path, reads)
}
