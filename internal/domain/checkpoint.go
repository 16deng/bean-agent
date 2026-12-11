package domain

// ApprovalCheckpoint is the write receipt for a single approval event.
type ApprovalCheckpoint struct {
	Seq      int64  `json:"event_seq"`
	Revision int    `json:"revision"`
	Digest   string `json:"sha256"`
	State    string `json:"state"`
	Path     string `json:"path,omitempty"`
	Problem  string `json:"problem,omitempty"`
}
