package domain

import (
	"bytes"
	"encoding/json"
	"math"
	"time"
)

type WorkflowAcceptanceRequest struct {
	DeliveryDigest string `json:"delivery_digest"`
}

func (r *WorkflowAcceptanceRequest) UnmarshalJSON(raw []byte) error {
	// A sign-off request must identify exactly one digest.
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return Invalid
	}
	name, err := dec.Token()
	if err != nil || name != "delivery_digest" {
		return Invalid
	}
	var digest string
	if err := dec.Decode(&digest); err != nil || !ValidDigest(digest) {
		return Invalid
	}
	token, err = dec.Token()
	if err != nil || token != json.Delim('}') {
		return Invalid
	}
	r.DeliveryDigest = digest
	return nil
}

type WorkflowAcceptanceReceipt struct {
	ProjectID      string    `json:"project_id"`
	PlanRevision   int       `json:"plan_revision"`
	PlanDigest     string    `json:"plan_digest"`
	IssueID        string    `json:"issue_id"`
	RunID          string    `json:"run_id"`
	Attempt        int       `json:"attempt"`
	DeliveryID     string    `json:"delivery_id"`
	DeliveryDigest string    `json:"delivery_digest"`
	AcceptedBy     string    `json:"accepted_by"`
	AcceptedAt     time.Time `json:"accepted_at"`
}

func (r WorkflowAcceptanceReceipt) Validate(projectID, deliveryID, digest string) error {
	if !ValidProjectID(projectID) || r.ProjectID != projectID ||
		!ValidRequestKey(deliveryID) || r.DeliveryID != deliveryID ||
		!ValidDigest(digest) || r.DeliveryDigest != digest || !ValidDigest(r.PlanDigest) ||
		!ValidRequestKey(r.IssueID) || !ValidRequestKey(r.RunID) ||
		r.PlanRevision < 1 || r.PlanRevision > math.MaxInt32 || r.Attempt < 1 || r.Attempt > math.MaxInt32 ||
		(r.AcceptedBy != "owner" && r.AcceptedBy != "main") || r.AcceptedAt.IsZero() {
		return BadArtifact
	}
	return nil
}
