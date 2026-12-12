package client

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// StartWorkflowReview starts the exact read-only assignment returned by Claim.
func (d DeviceClient) StartWorkflowReview(ctx context.Context, projectID string, request domain.WorkflowReviewStartRequest) (domain.WorkflowReviewStartReceipt, error) {
	if !domain.ValidProjectID(projectID) || request.Validate() != nil {
		return domain.WorkflowReviewStartReceipt{}, domain.Invalid
	}
	claim := request.Claim
	raw, err := d.requestWorkflowReview(ctx, projectID, claim.RunID, claim.Attempt, "review-start", request)
	if err != nil {
		return domain.WorkflowReviewStartReceipt{}, err
	}
	var receipt domain.WorkflowReviewStartReceipt
	var upstream []json.RawMessage
	fields := workflowExecutionReceiptFields(&receipt.WorkflowStartReceipt)
	fields["target_delivery_id"] = &receipt.TargetDeliveryID
	fields["target_delivery_sha256"] = &receipt.TargetDeliveryDigest
	fields["target_run_id"] = &receipt.TargetRunID
	fields["target_attempt"] = &receipt.TargetAttempt
	fields["write_paths"] = &receipt.WritePaths
	fields["upstream_deliveries"] = &upstream
	expected := domain.WorkflowStartRequest{RunID: claim.RunID, Attempt: claim.Attempt, Revision: claim.Revision,
		Digest: claim.Digest, Harness: claim.Harness, BaseCommit: request.BaseCommit}
	if !utf8.Valid(raw) || !exactFields(raw, fields) || !validWorkflowExecutionReceipt(receipt.WorkflowStartReceipt, projectID, expected) ||
		receipt.TargetDeliveryID != claim.DeliveryID || receipt.TargetDeliveryDigest != claim.DeliveryDigest ||
		receipt.TargetAttempt != claim.Attempt-1 || !validWorkflowID(receipt.TargetRunID, "run_") || receipt.TargetRunID == claim.RunID ||
		receipt.WritePaths == nil || len(receipt.WritePaths) != 0 || upstream == nil {
		return domain.WorkflowReviewStartReceipt{}, invalidReply
	}
	deliveryID, _ := (domain.WorkflowExecuteCompletion{RunID: receipt.TargetRunID}).EvidenceIDs()
	receipt.UpstreamDeliveries, err = decodeWorkflowUpstreamDeliveries(upstream)
	if err != nil || deliveryID != receipt.TargetDeliveryID {
		return domain.WorkflowReviewStartReceipt{}, invalidReply
	}
	seen := map[string]bool{deliveryID: true}
	for _, pin := range receipt.UpstreamDeliveries {
		if seen[pin.DeliveryID] {
			return domain.WorkflowReviewStartReceipt{}, invalidReply
		}
		seen[pin.DeliveryID] = true
	}
	return receipt, nil
}
