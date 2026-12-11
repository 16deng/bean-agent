package domain

const WorkNotePageSize = 64

type WorkNoteInput struct {
	InputDigest string `json:"input_sha256"`
	Digest      string `json:"sha256"`
	Markdown    []byte `json:"markdown"`
}

func (n WorkNoteInput) Validate() error {
	if !ValidDigest(n.InputDigest) || !validProjectMarkdown(n.Markdown, n.Digest) {
		return Invalid
	}
	return nil
}

type WorkNoteRef struct {
	ID      int64  `json:"note_id"`
	Issue   int    `json:"issue_id"`
	Run     int    `json:"run_id"`
	Attempt string `json:"attempt_id"`
	Digest  string `json:"sha256"`
}

// WorkNoteSelection identifies exact Markdown from one Issue's work record.
type WorkNoteSelection struct {
	Issue  int    `json:"issue_id"`
	ID     int64  `json:"note_id"`
	Digest string `json:"sha256"`
}

func (s WorkNoteSelection) Validate() error {
	if s.Issue < 1 || s.ID < 1 || !ValidDigest(s.Digest) {
		return Invalid
	}
	return nil
}

func (s WorkNoteSelection) Matches(note WorkNoteRef) bool {
	return s.Issue == note.Issue && s.ID == note.ID && s.Digest == note.Digest
}

func (n WorkNoteRef) Validate() error {
	if n.ID < 1 || n.Issue < 1 || n.Run < 1 || !ValidRequestKey(n.Attempt) || !ValidDigest(n.Digest) {
		return Invalid
	}
	return nil
}

type WorkNote struct {
	WorkNoteRef
	Markdown []byte `json:"markdown"`
}

func (n WorkNote) Validate() error {
	if n.WorkNoteRef.Validate() != nil || !validProjectMarkdown(n.Markdown, n.Digest) {
		return Invalid
	}
	return nil
}

type WorkNotePage struct {
	Issue     int           `json:"issue_id"`
	NextAfter int64         `json:"next_after"`
	More      bool          `json:"more_notes"`
	Notes     []WorkNoteRef `json:"notes"`
}
