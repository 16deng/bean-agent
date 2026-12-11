package domain

type ConflictSummary struct {
	Thread          string `json:"thread_id"`
	Issue           int    `json:"issue_id"`
	Run             int    `json:"run_id"`
	Attempt         string `json:"attempt_id"`
	CurrentDigest   string `json:"current_sha256"`
	Path            string `json:"path"`
	BaseDigest      string `json:"base_sha256"`
	CandidateDigest string `json:"candidate_sha256"`
}

type ConflictSnapshot struct {
	ConflictSummary
	Base      []byte `json:"base"`
	Current   []byte `json:"current"`
	Candidate []byte `json:"candidate"`
}
