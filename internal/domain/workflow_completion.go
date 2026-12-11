package domain

import (
	"encoding/json"
	"math"
)

type WorkflowExecuteCompletion struct {
	ProjectID     string `json:"project_id"`
	PlanRevision  int    `json:"plan_revision"`
	PlanDigest    string `json:"plan_digest"`
	IssueID       string `json:"issue_id"`
	RunID         string `json:"run_id"`
	Attempt       int    `json:"attempt"`
	CompletionKey string `json:"completion_key"`
	WorkflowDeliveryEvidence
	WorkNote string `json:"work_note"`
}

// Digests binds a completion key to its exact attempt, evidence, and work note.
func (c WorkflowExecuteCompletion) Digests() (patchSHA, deliveryDigest, payloadSHA string, err error) {
	if !ValidProjectID(c.ProjectID) || !ValidDigest(c.PlanDigest) ||
		!ValidRequestKey(c.IssueID) || !ValidRequestKey(c.RunID) || !ValidRequestKey(c.CompletionKey) ||
		c.PlanRevision < 1 || c.PlanRevision > math.MaxInt32 || c.Attempt < 1 || c.Attempt > math.MaxInt32 ||
		len(c.WorkNote) > MaxProjectMarkdownBytes || !validEvidenceText(c.WorkNote) {
		return "", "", "", Invalid
	}
	patch, delivery, err := c.WorkflowDeliveryEvidence.Digests()
	if err != nil {
		return "", "", "", err
	}
	serialized, err := json.Marshal(c)
	if err != nil {
		return "", "", "", err
	}
	return patch, delivery, Hash(serialized), nil
}

type WorkflowCompletionReceipt struct {
	ProjectID      string `json:"project_id"`
	PlanRevision   int    `json:"plan_revision"`
	PlanDigest     string `json:"plan_digest"`
	IssueID        string `json:"issue_id"`
	RunID          string `json:"run_id"`
	Attempt        int    `json:"attempt"`
	CompletionKey  string `json:"completion_key"`
	PayloadSHA     string `json:"payload_sha256"`
	DeliveryID     string `json:"delivery_id"`
	DeliveryDigest string `json:"delivery_digest"`
	WorkNoteID     string `json:"work_note_id,omitempty"`
}
