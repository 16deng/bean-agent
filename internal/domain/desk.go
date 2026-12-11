package domain

type PendingDeskEntry struct {
	IssueID         int    `json:"issue_id"`
	RunID           int    `json:"run_id"`
	Revision        int    `json:"revision"`
	CandidateSHA256 string `json:"candidate_sha256"`
	ActualPath      string `json:"actual_path"`
}

type PendingDesk struct {
	Thread  string             `json:"thread_id"`
	Pending []PendingDeskEntry `json:"pending"`
}
