package domain

type ReviewInput struct {
	Run       int    `json:"run_id"`
	Attempt   string `json:"attempt_id"`
	Digest    string `json:"candidate_sha256"`
	Goal      string `json:"goal"`
	Suite     string `json:"test_suite_sha256"`
	Candidate []byte `json:"candidate"`
}

type Review struct {
	Run      int    `json:"run_id"`
	Attempt  string `json:"attempt_id"`
	Digest   string `json:"candidate_sha256"`
	Verdict  string `json:"verdict"`
	Reason   string `json:"reason"`
	Evidence string `json:"evidence"`
}

const ReviewRequired Fault = "review_required"

type ReviewVersion struct {
	Run     int    `json:"run_id"`
	Attempt string `json:"attempt_id,omitempty"`
	Digest  string `json:"candidate_sha256,omitempty"`
	State   string `json:"issue_state"`
	Verdict string `json:"verdict,omitempty"`
	Reason  string `json:"reason,omitempty"`
}
type VersionHistory struct {
	Thread   string          `json:"thread_id"`
	Issue    int             `json:"issue_id"`
	Versions []ReviewVersion `json:"versions"`
}
