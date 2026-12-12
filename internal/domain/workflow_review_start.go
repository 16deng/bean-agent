package domain

import "encoding/json"

// WorkflowReviewStartRequest binds the claimed review to its approved Git base.
type WorkflowReviewStartRequest struct {
	Claim      WorkflowReviewClaimRequest
	BaseCommit string
}

func (r WorkflowReviewStartRequest) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		WorkflowReviewClaimRequest
		BaseCommit string `json:"base_commit"`
	}{r.Claim, r.BaseCommit})
}

func (r *WorkflowReviewStartRequest) UnmarshalJSON(raw []byte) error {
	var request WorkflowReviewStartRequest
	fields := workflowReviewClaimFields(&request.Claim)
	fields["base_commit"] = &request.BaseCommit
	if err := decodeWorkflowFields(raw, fields); err != nil {
		return err
	}
	*r = request
	return nil
}

func (r WorkflowReviewStartRequest) Validate() error {
	if r.Claim.Validate() != nil || !ValidGitCommit(r.BaseCommit) {
		return Invalid
	}
	return nil
}

// WorkflowReviewStartReceipt confirms the exact target and its read-only scope.
type WorkflowReviewStartReceipt struct {
	WorkflowStartReceipt
	TargetDeliveryID     string                     `json:"target_delivery_id"`
	TargetDeliveryDigest string                     `json:"target_delivery_sha256"`
	TargetRunID          string                     `json:"target_run_id"`
	TargetAttempt        int                        `json:"target_attempt"`
	WritePaths           []string                   `json:"write_paths"`
	UpstreamDeliveries   []WorkflowUpstreamDelivery `json:"upstream_deliveries"`
}
