package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// ClaimWorkflowReview requests one read-only assignment for an exact review attempt.
func (d DeviceClient) ClaimWorkflowReview(ctx context.Context, projectID string, request domain.WorkflowReviewClaimRequest) (domain.WorkflowReviewClaimReceipt, error) {
	if !domain.ValidProjectID(projectID) || request.Validate() != nil {
		return domain.WorkflowReviewClaimReceipt{}, domain.Invalid
	}
	raw, err := d.requestWorkflowReview(ctx, projectID, request.RunID, request.Attempt, "review-claim", request)
	if err != nil {
		return domain.WorkflowReviewClaimReceipt{}, err
	}
	var receipt domain.WorkflowReviewClaimReceipt
	var upstream []json.RawMessage
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{
		"project_id": &receipt.ProjectID, "plan_revision": &receipt.PlanRevision, "plan_digest": &receipt.PlanDigest,
		"run_id": &receipt.RunID, "attempt": &receipt.Attempt, "issue_id": &receipt.IssueID, "issue_key": &receipt.IssueKey,
		"kind": &receipt.Kind, "device": &receipt.Device, "generation": &receipt.Generation,
		"harness": &receipt.Harness, "status": &receipt.Status, "base_commit": &receipt.BaseCommit,
		"write_paths": &receipt.WritePaths, "upstream_deliveries": &upstream,
		"target_delivery_id": &receipt.TargetDeliveryID, "target_delivery_sha256": &receipt.TargetDeliveryDigest,
		"target_run_id": &receipt.TargetRunID, "target_attempt": &receipt.TargetAttempt,
	}) || upstream == nil {
		return domain.WorkflowReviewClaimReceipt{}, invalidReply
	}
	ticketHash := domain.Hash([]byte(d.ticket))
	if receipt.Device == d.ticket || receipt.Generation == d.ticket || receipt.Device == ticketHash || receipt.Generation == ticketHash {
		return domain.WorkflowReviewClaimReceipt{}, invalidReply
	}
	receipt.UpstreamDeliveries, err = decodeWorkflowUpstreamDeliveries(upstream)
	deliveryID, _ := (domain.WorkflowExecuteCompletion{RunID: receipt.TargetRunID}).EvidenceIDs()
	if err != nil || receipt.Validate(projectID, request) != nil || deliveryID != request.DeliveryID {
		return domain.WorkflowReviewClaimReceipt{}, invalidReply
	}
	return receipt, nil
}

func (d DeviceClient) requestWorkflowReview(ctx context.Context, projectID, runID string, attempt int, action string, request any) (json.RawMessage, error) {
	if d.addr == "" || !domain.ValidDigest(d.ticket) {
		return nil, domain.InvalidDeviceTicket
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/%s", url.PathEscape(projectID), url.PathEscape(runID), attempt, action)
	var status int
	// Leave replay after a transport failure to the caller.
	raw, err := (Client{Addr: d.addr}).sendRequest(ctx, http.MethodPut, path, request, http.StatusOK, "Device "+d.ticket, true, &status, maxReply, false)
	if err != nil {
		return nil, workflowDeviceTransitionError(status, err)
	}
	return raw, nil
}
