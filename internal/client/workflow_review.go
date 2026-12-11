package client

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) DelegateWorkflowReview(ctx context.Context, projectID string, r domain.WorkflowReviewRequest) (domain.WorkflowReviewReceipt, error) {
	if !domain.ValidProjectID(projectID) || r.Validate() != nil {
		return domain.WorkflowReviewReceipt{}, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/plans/" + strconv.Itoa(r.Revision) +
		"/issues/" + url.PathEscape(r.IssueKey) + "/review-requests/" + url.PathEscape(r.IdempotencyKey)
	raw, err := c.call(ctx, http.MethodPut, path, domain.WorkflowReviewSelection{
		PlanDigest: r.Digest, DeliveryID: r.DeliveryID, DeliveryDigest: r.DeliveryDigest,
	}, http.StatusOK)
	if err != nil {
		return domain.WorkflowReviewReceipt{}, err
	}
	var receipt domain.WorkflowReviewReceipt
	var upstream []json.RawMessage
	if !exactFields(raw, map[string]any{
		"project_id": &receipt.ProjectID, "plan_revision": &receipt.PlanRevision, "plan_digest": &receipt.PlanDigest,
		"issue_key": &receipt.IssueKey, "issue_id": &receipt.IssueID, "run_id": &receipt.RunID,
		"attempt": &receipt.Attempt, "kind": &receipt.Kind, "idempotency_key": &receipt.IdempotencyKey,
		"request_payload_sha256": &receipt.RequestPayloadSHA256, "upstream_deliveries": &upstream, "created_at": &receipt.CreatedAt,
		"target_delivery_id": &receipt.TargetDeliveryID, "target_delivery_sha256": &receipt.TargetDeliveryDigest,
	}) || receipt.ProjectID != projectID || receipt.PlanRevision != r.Revision || receipt.PlanDigest != r.Digest ||
		receipt.IssueKey != r.IssueKey || receipt.IdempotencyKey != r.IdempotencyKey ||
		receipt.RequestPayloadSHA256 != r.PayloadDigest(projectID) || receipt.Kind != "review" ||
		receipt.Attempt < 2 || receipt.Attempt > math.MaxInt32 ||
		receipt.TargetDeliveryID != r.DeliveryID || receipt.TargetDeliveryDigest != r.DeliveryDigest ||
		!validWorkflowID(receipt.IssueID, "issue_") || !validWorkflowID(receipt.RunID, "run_") ||
		receipt.CreatedAt.IsZero() || upstream == nil {
		return domain.WorkflowReviewReceipt{}, invalidReply
	}
	receipt.UpstreamDeliveries, err = decodeWorkflowUpstreamDeliveries(upstream)
	if err != nil {
		return domain.WorkflowReviewReceipt{}, err
	}
	return receipt, nil
}
