package client

import (
	"context"
	"encoding/json"
	"time"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// StartWorkflowReview starts the exact read-only assignment returned by Claim.
func (d DeviceClient) StartWorkflowReview(ctx context.Context, projectID string, request domain.WorkflowReviewStartRequest) (domain.WorkflowReviewStartReceipt, error) {
	raw, err := d.requestAssignedWorkflowReview(ctx, projectID, request, "review-start")
	if err != nil {
		return domain.WorkflowReviewStartReceipt{}, err
	}
	return decodeRunningWorkflowReview(raw, projectID, request, nil)
}

// HeartbeatWorkflowReview refreshes an already running read-only assignment.
func (d DeviceClient) HeartbeatWorkflowReview(ctx context.Context, projectID string, request domain.WorkflowReviewStartRequest) (domain.WorkflowReviewHeartbeatReceipt, error) {
	raw, err := d.requestAssignedWorkflowReview(ctx, projectID, request, "review-heartbeat")
	if err != nil {
		return domain.WorkflowReviewHeartbeatReceipt{}, err
	}
	var receipt domain.WorkflowReviewHeartbeatReceipt
	receipt.WorkflowReviewStartReceipt, err = decodeRunningWorkflowReview(raw, projectID, request, &receipt.LastHeartbeatAt)
	if err != nil || receipt.LastHeartbeatAt.IsZero() {
		return domain.WorkflowReviewHeartbeatReceipt{}, invalidReply
	}
	return receipt, nil
}

func (d DeviceClient) requestAssignedWorkflowReview(ctx context.Context, projectID string, request domain.WorkflowReviewStartRequest, action string) (json.RawMessage, error) {
	if !domain.ValidProjectID(projectID) || request.Validate() != nil {
		return nil, domain.Invalid
	}
	return d.requestWorkflowReview(ctx, projectID, request.Claim.RunID, request.Claim.Attempt, action, request)
}

func decodeRunningWorkflowReview(raw json.RawMessage, projectID string, request domain.WorkflowReviewStartRequest, heartbeat *time.Time) (domain.WorkflowReviewStartReceipt, error) {
	claim := request.Claim
	var receipt domain.WorkflowReviewStartReceipt
	var upstream []json.RawMessage
	fields := workflowExecutionReceiptFields(&receipt.WorkflowStartReceipt)
	if heartbeat != nil {
		fields["last_heartbeat_at"] = heartbeat
	}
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
	pins, err := decodeWorkflowUpstreamDeliveries(upstream)
	if err != nil || deliveryID != receipt.TargetDeliveryID {
		return domain.WorkflowReviewStartReceipt{}, invalidReply
	}
	seen := map[string]bool{deliveryID: true}
	for _, pin := range pins {
		if seen[pin.DeliveryID] {
			return domain.WorkflowReviewStartReceipt{}, invalidReply
		}
		seen[pin.DeliveryID] = true
	}
	receipt.UpstreamDeliveries = pins
	return receipt, nil
}
