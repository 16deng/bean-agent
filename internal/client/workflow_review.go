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
	raw, err := c.call(ctx, http.MethodPut, path, domain.WorkflowDeliverySelection{
		PlanDigest: r.Digest, DeliveryID: r.DeliveryID, DeliveryDigest: r.DeliveryDigest,
	}, http.StatusOK)
	if err != nil {
		return domain.WorkflowReviewReceipt{}, err
	}
	var receipt domain.WorkflowReviewReceipt
	var upstream []json.RawMessage
	fields := workflowRunReceiptFields(&receipt.WorkflowRunReceipt, &upstream)
	fields["target_delivery_id"], fields["target_delivery_sha256"] = &receipt.TargetDeliveryID, &receipt.TargetDeliveryDigest
	if !exactFields(raw, fields) || receipt.ProjectID != projectID || receipt.PlanRevision != r.Revision || receipt.PlanDigest != r.Digest ||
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
