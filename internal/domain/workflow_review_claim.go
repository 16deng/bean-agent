package domain

import "math"

// WorkflowReviewClaimRequest selects a review attempt and its exact delivery.
type WorkflowReviewClaimRequest struct {
	RunID          string `json:"-"`
	Attempt        int    `json:"-"`
	Revision       int    `json:"revision"`
	Digest         string `json:"digest"`
	Harness        string `json:"harness"`
	DeliveryID     string `json:"delivery_id"`
	DeliveryDigest string `json:"delivery_digest"`
}

func (r *WorkflowReviewClaimRequest) UnmarshalJSON(raw []byte) error {
	var request WorkflowReviewClaimRequest
	if err := decodeWorkflowFields(raw, workflowReviewClaimFields(&request)); err != nil {
		return err
	}
	*r = request
	return nil
}

func workflowReviewClaimFields(request *WorkflowReviewClaimRequest) map[string]any {
	return map[string]any{
		"revision": &request.Revision, "digest": &request.Digest, "harness": &request.Harness,
		"delivery_id": &request.DeliveryID, "delivery_digest": &request.DeliveryDigest,
	}
}

func (r WorkflowReviewClaimRequest) Validate() error {
	claim := WorkflowClaimRequest{RunID: r.RunID, Revision: r.Revision, Digest: r.Digest, Harness: r.Harness}
	if claim.Validate() != nil || r.Attempt < 2 || r.Attempt > math.MaxInt32 ||
		!ValidRequestKey(r.DeliveryID) || !ValidDigest(r.DeliveryDigest) {
		return Invalid
	}
	return nil
}

// WorkflowReviewClaimReceipt binds a read-only assignment to its execute delivery.
type WorkflowReviewClaimReceipt struct {
	WorkflowClaimReceipt
	TargetDeliveryID     string `json:"target_delivery_id"`
	TargetDeliveryDigest string `json:"target_delivery_sha256"`
	TargetRunID          string `json:"target_run_id"`
	TargetAttempt        int    `json:"target_attempt"`
}

func (r WorkflowReviewClaimReceipt) Validate(projectID string, request WorkflowReviewClaimRequest) error {
	if !ValidProjectID(projectID) || request.Validate() != nil ||
		r.ProjectID != projectID || r.PlanRevision != request.Revision || r.PlanDigest != request.Digest ||
		r.RunID != request.RunID || r.Attempt != request.Attempt || r.Harness != request.Harness ||
		r.Kind != "review" || r.Status != "claimed" || !validWorkflowClaimID(r.IssueID, "issue_") ||
		!ValidRequestKey(r.IssueKey) || !ValidRequestKey(r.Device) || !ValidDigest(r.Generation) || r.Device == r.Generation ||
		!ValidGitCommit(r.BaseCommit) || r.WritePaths == nil || len(r.WritePaths) != 0 || r.UpstreamDeliveries == nil ||
		r.TargetDeliveryID != request.DeliveryID || r.TargetDeliveryDigest != request.DeliveryDigest ||
		!validWorkflowClaimID(r.TargetRunID, "run_") || r.TargetRunID == r.RunID || r.TargetAttempt != r.Attempt-1 {
		return Invalid
	}
	issueKeys := make(map[string]bool, len(r.UpstreamDeliveries))
	deliveryIDs := make(map[string]bool, len(r.UpstreamDeliveries))
	for _, pin := range r.UpstreamDeliveries {
		if !ValidRequestKey(pin.IssueKey) || pin.IssueKey == r.IssueKey || issueKeys[pin.IssueKey] ||
			!ValidRequestKey(pin.DeliveryID) || pin.DeliveryID == r.TargetDeliveryID || deliveryIDs[pin.DeliveryID] || !ValidDigest(pin.Digest) {
			return Invalid
		}
		issueKeys[pin.IssueKey] = true
		deliveryIDs[pin.DeliveryID] = true
	}
	return nil
}
