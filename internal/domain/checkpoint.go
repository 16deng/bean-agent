package domain

// MaxCheckpoint allows room for a full report and its literal Markdown fence.
const MaxCheckpoint = 32 * 1024

// Checkpoint is the write receipt for a decision in the original discussion.
type Checkpoint struct {
	Seq      int64  `json:"event_seq"`
	Kind     string `json:"kind"`
	Revision int    `json:"revision"`
	Digest   string `json:"sha256"`
	State    string `json:"state"`
	Path     string `json:"path,omitempty"`
	Problem  string `json:"problem,omitempty"`
}
