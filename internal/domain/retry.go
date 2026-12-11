package domain

import "time"

type RetryCheck struct {
	Run          int       `json:"run_id"`
	Previous     string    `json:"previous_attempt_id"`
	Next         string    `json:"next_attempt_id"`
	Hash         string    `json:"input_sha256"`
	Evidence     string    `json:"stopped_evidence"`
	By           string    `json:"checked_by"`
	At           time.Time `json:"checked_at"`
	ArchivedHash string    `json:"archived_sha256,omitempty"`
}

type ArchivedCode struct {
	Run     int    `json:"run_id"`
	Attempt string `json:"attempt_id"`
	Hash    string `json:"sha256"`
	Code    []byte `json:"source"`
}
