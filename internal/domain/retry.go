package domain

import "time"

type RetryCheck struct {
	Run      int       `json:"run_id"`
	Previous string    `json:"previous_attempt_id"`
	Next     string    `json:"next_attempt_id"`
	Hash     string    `json:"input_sha256"`
	Evidence string    `json:"stopped_evidence"`
	By       string    `json:"checked_by"`
	At       time.Time `json:"checked_at"`
}
