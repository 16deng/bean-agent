package domain

import (
	"encoding/json"
	"math"
	"strings"
	"time"
)

type WorkflowReviewCompletion struct {
	ProjectID      string `json:"project_id"`
	PlanRevision   int    `json:"plan_revision"`
	PlanDigest     string `json:"plan_digest"`
	IssueID        string `json:"issue_id"`
	RunID          string `json:"run_id"`
	Attempt        int    `json:"attempt"`
	CompletionKey  string `json:"completion_key"`
	DeliveryID     string `json:"delivery_id"`
	DeliveryDigest string `json:"delivery_digest"`
	Verdict        string `json:"verdict"`
	Reason         string `json:"reason"`
}

func (c *WorkflowReviewCompletion) UnmarshalJSON(raw []byte) error {
	var completion WorkflowReviewCompletion
	if err := decodeWorkflowFields(raw, map[string]any{
		"project_id": &completion.ProjectID, "plan_revision": &completion.PlanRevision, "plan_digest": &completion.PlanDigest,
		"issue_id": &completion.IssueID, "run_id": &completion.RunID, "attempt": &completion.Attempt,
		"completion_key": &completion.CompletionKey, "delivery_id": &completion.DeliveryID, "delivery_digest": &completion.DeliveryDigest,
		"verdict": &completion.Verdict, "reason": &completion.Reason,
	}); err != nil {
		return err
	}
	*c = completion
	return nil
}

func (c WorkflowReviewCompletion) Digest() (string, error) {
	if !ValidProjectID(c.ProjectID) || c.PlanRevision < 1 || c.PlanRevision > math.MaxInt32 || !ValidDigest(c.PlanDigest) ||
		!ValidRequestKey(c.IssueID) || !ValidRequestKey(c.RunID) || c.Attempt < 2 || c.Attempt > math.MaxInt32 ||
		!ValidRequestKey(c.CompletionKey) || !ValidRequestKey(c.DeliveryID) || !ValidDigest(c.DeliveryDigest) ||
		(c.Verdict != "approved" && c.Verdict != "rejected") ||
		strings.TrimSpace(c.Reason) == "" || len(c.Reason) > MaxProjectMarkdownBytes || !validEvidenceText(c.Reason) {
		return "", Invalid
	}
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return Hash(body), nil
}

type WorkflowReviewCompletionReceipt struct {
	ProjectID      string    `json:"project_id"`
	PlanRevision   int       `json:"plan_revision"`
	PlanDigest     string    `json:"plan_digest"`
	IssueID        string    `json:"issue_id"`
	RunID          string    `json:"run_id"`
	Attempt        int       `json:"attempt"`
	CompletionKey  string    `json:"completion_key"`
	DeliveryID     string    `json:"delivery_id"`
	DeliveryDigest string    `json:"delivery_digest"`
	Verdict        string    `json:"verdict"`
	PayloadSHA     string    `json:"payload_sha256"`
	Archived       bool      `json:"archived"`
	RecordedAt     time.Time `json:"recorded_at"`
}
