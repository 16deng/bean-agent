package domain

import "math"

const MaxWorkflowEligibleRuns = 100

type WorkflowEligibleRunsRequest struct {
	Harness string `json:"harness"`
	Role    string `json:"role"`
	Kind    string `json:"kind"`
	Limit   int    `json:"limit"`
}

func (r *WorkflowEligibleRunsRequest) UnmarshalJSON(raw []byte) error {
	var request WorkflowEligibleRunsRequest
	if err := decodeWorkflowFields(raw, map[string]any{
		"harness": &request.Harness, "role": &request.Role, "kind": &request.Kind, "limit": &request.Limit,
	}); err != nil || request.Validate() != nil {
		return Invalid
	}
	*r = request
	return nil
}

func (r WorkflowEligibleRunsRequest) Validate() error {
	if !ValidRequestKey(r.Harness) || !ValidRequestKey(r.Role) || (r.Kind != "execute" && r.Kind != "review") ||
		r.Limit < 1 || r.Limit > MaxWorkflowEligibleRuns {
		return Invalid
	}
	return nil
}

// WorkflowEligibleRun carries the identifiers needed to ask for a claim.
type WorkflowEligibleRun struct {
	ProjectID            string `json:"project_id"`
	PlanRevision         int    `json:"plan_revision"`
	PlanDigest           string `json:"plan_digest"`
	IssueID              string `json:"issue_id"`
	IssueKey             string `json:"issue_key"`
	RunID                string `json:"run_id"`
	Attempt              int    `json:"attempt"`
	Kind                 string `json:"kind"`
	TargetDeliveryID     string `json:"target_delivery_id,omitempty"`
	TargetDeliveryDigest string `json:"target_delivery_sha256,omitempty"`
	TargetRunID          string `json:"target_run_id,omitempty"`
	TargetAttempt        int    `json:"target_attempt,omitempty"`
}

func (r WorkflowEligibleRun) Validate(projectID string, request WorkflowEligibleRunsRequest) error {
	if request.Validate() != nil || !ValidProjectID(projectID) || r.ProjectID != projectID || r.Kind != request.Kind ||
		!validWorkflowClaimID(r.IssueID, "issue_") || !ValidRequestKey(r.IssueKey) || r.Attempt < 1 || r.Attempt > math.MaxInt32 {
		return Invalid
	}
	claim := WorkflowClaimRequest{RunID: r.RunID, Revision: r.PlanRevision, Digest: r.PlanDigest, Harness: request.Harness}
	if r.Kind == "execute" {
		if claim.Validate() != nil || r.TargetDeliveryID != "" || r.TargetDeliveryDigest != "" || r.TargetRunID != "" || r.TargetAttempt != 0 {
			return Invalid
		}
		return nil
	}
	review := WorkflowReviewClaimRequest{
		RunID: claim.RunID, Attempt: r.Attempt, Revision: claim.Revision, Digest: claim.Digest, Harness: claim.Harness,
		DeliveryID: r.TargetDeliveryID, DeliveryDigest: r.TargetDeliveryDigest,
	}
	if review.Validate() != nil || !validWorkflowClaimID(r.TargetRunID, "run_") || r.TargetRunID == r.RunID || r.TargetAttempt != r.Attempt-1 {
		return Invalid
	}
	return nil
}
