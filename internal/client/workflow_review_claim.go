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
	if d.addr == "" || !domain.ValidDigest(d.ticket) {
		return domain.WorkflowReviewClaimReceipt{}, domain.InvalidDeviceTicket
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/review-claim", url.PathEscape(projectID), url.PathEscape(request.RunID), request.Attempt)
	var status int
	// Let callers decide when to repeat an uncertain claim, including transport failures.
	raw, err := (Client{Addr: d.addr}).sendRequest(ctx, http.MethodPut, path, request, http.StatusOK, "Device "+d.ticket, true, &status, maxReply, false)
	if err != nil {
		return domain.WorkflowReviewClaimReceipt{}, workflowDeviceTransitionError(status, err)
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
