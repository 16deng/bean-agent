package domain

import (
	"encoding/json"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const MaxWorkflowStoppedEvidenceBytes = 512

type WorkflowExecuteRetryRequest struct {
	WorkflowRunRequest
	BaseCommit      string `json:"base_commit"`
	PreviousRunID   string `json:"previous_run_id"`
	PreviousAttempt int    `json:"previous_attempt"`
	WorkerStopped   bool   `json:"worker_stopped"`
	StoppedEvidence string `json:"stopped_evidence"`
}

func (r WorkflowExecuteRetryRequest) Validate() error {
	if r.WorkflowRunRequest.Validate() != nil || !ValidGitCommit(r.BaseCommit) || !ValidRequestKey(r.PreviousRunID) ||
		r.PreviousAttempt < 1 || r.PreviousAttempt > math.MaxInt32 || !r.WorkerStopped ||
		len(r.StoppedEvidence) > MaxWorkflowStoppedEvidenceBytes || !utf8.ValidString(r.StoppedEvidence) ||
		strings.ContainsFunc(r.StoppedEvidence, unicode.IsControl) ||
		!strings.ContainsFunc(r.StoppedEvidence, func(ch rune) bool {
			return unicode.IsGraphic(ch) && !unicode.IsSpace(ch) && !unicode.IsMark(ch)
		}) {
		return Invalid
	}
	return nil
}

func (r WorkflowExecuteRetryRequest) PayloadDigest(projectID string) string {
	payload := struct {
		ScopeDigest     string `json:"scope_sha256"`
		Kind            string `json:"kind"`
		BaseCommit      string `json:"base_commit"`
		PreviousRunID   string `json:"previous_run_id"`
		PreviousAttempt int    `json:"previous_attempt"`
		WorkerStopped   bool   `json:"worker_stopped"`
		StoppedEvidence string `json:"stopped_evidence"`
	}{r.WorkflowRunRequest.PayloadDigest(projectID), "execute_retry", r.BaseCommit, r.PreviousRunID, r.PreviousAttempt, r.WorkerStopped, r.StoppedEvidence}
	body, _ := json.Marshal(payload)
	return Hash(body)
}

type WorkflowExecuteRetryReceipt struct {
	WorkflowRunReceipt
	BaseCommit      string    `json:"base_commit"`
	PreviousRunID   string    `json:"previous_run_id"`
	PreviousAttempt int       `json:"previous_attempt"`
	StoppedEvidence string    `json:"stopped_evidence"`
	CheckedBy       string    `json:"checked_by"`
	CheckedAt       time.Time `json:"checked_at"`
}
