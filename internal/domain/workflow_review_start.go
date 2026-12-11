package domain

// WorkflowReviewStartRequest binds the claimed review to its approved Git base.
type WorkflowReviewStartRequest struct {
	Claim      WorkflowReviewClaimRequest
	BaseCommit string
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
