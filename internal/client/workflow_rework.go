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

func (c Client) DelegateWorkflowRework(ctx context.Context, projectID string, r domain.WorkflowReworkRequest) (domain.WorkflowReworkReceipt, error) {
	if !domain.ValidProjectID(projectID) || r.Validate() != nil {
		return domain.WorkflowReworkReceipt{}, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/plans/" + strconv.Itoa(r.Revision) +
		"/issues/" + url.PathEscape(r.IssueKey) + "/rework-requests/" + url.PathEscape(r.IdempotencyKey)
	raw, err := c.call(ctx, http.MethodPut, path, domain.WorkflowDeliverySelection{
		PlanDigest: r.Digest, DeliveryID: r.DeliveryID, DeliveryDigest: r.DeliveryDigest,
	}, http.StatusOK)
	if err != nil {
		return domain.WorkflowReworkReceipt{}, err
	}
	var receipt domain.WorkflowReworkReceipt
	var upstream []json.RawMessage
	fields := workflowRunReceiptFields(&receipt.WorkflowRunReceipt, &upstream)
	fields["previous_delivery_id"], fields["previous_delivery_sha256"] = &receipt.PreviousDeliveryID, &receipt.PreviousDeliveryDigest
	if !exactFields(raw, fields) || receipt.ProjectID != projectID || receipt.PlanRevision != r.Revision || receipt.PlanDigest != r.Digest ||
		receipt.IssueKey != r.IssueKey || receipt.IdempotencyKey != r.IdempotencyKey ||
		receipt.RequestPayloadSHA256 != r.PayloadDigest(projectID) || receipt.Kind != "execute" ||
		receipt.Attempt < 2 || receipt.Attempt > math.MaxInt32 ||
		receipt.PreviousDeliveryID != r.DeliveryID || receipt.PreviousDeliveryDigest != r.DeliveryDigest ||
		!validWorkflowID(receipt.IssueID, "issue_") || !validWorkflowID(receipt.RunID, "run_") ||
		receipt.CreatedAt.IsZero() || upstream == nil {
		return domain.WorkflowReworkReceipt{}, invalidReply
	}
	receipt.UpstreamDeliveries, err = decodeWorkflowUpstreamDeliveries(upstream)
	if err != nil {
		return domain.WorkflowReworkReceipt{}, err
	}
	return receipt, nil
}
