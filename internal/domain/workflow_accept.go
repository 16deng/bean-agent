package domain

import (
	"math"
	"time"
)

type WorkflowAcceptanceRequest struct {
	DeliveryDigest string `json:"delivery_digest"`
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
