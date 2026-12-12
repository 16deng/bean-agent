package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) DelegateWorkflowRun(ctx context.Context, projectID string, r domain.WorkflowRunRequest) (domain.WorkflowRunReceipt, error) {
	if !domain.ValidProjectID(projectID) {
		return domain.WorkflowRunReceipt{}, domain.Invalid
	}
	if err := r.Validate(); err != nil {
		return domain.WorkflowRunReceipt{}, err
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/plans/" + strconv.Itoa(r.Revision) +
		"/issues/" + url.PathEscape(r.IssueKey) + "/run-requests/" + url.PathEscape(r.IdempotencyKey)
	raw, err := c.call(ctx, http.MethodPut, path, map[string]string{"digest": r.Digest}, http.StatusOK)
	if err != nil {
		return domain.WorkflowRunReceipt{}, err
	}

	var receipt domain.WorkflowRunReceipt
	var upstream []json.RawMessage
	if !exactFields(raw, workflowRunReceiptFields(&receipt, &upstream)) ||
		receipt.ProjectID != projectID || receipt.PlanRevision != r.Revision || receipt.PlanDigest != r.Digest ||
		receipt.IssueKey != r.IssueKey || receipt.IdempotencyKey != r.IdempotencyKey ||
		receipt.RequestPayloadSHA256 != r.PayloadDigest(projectID) || receipt.Kind != "execute" || receipt.Attempt != 1 ||
		!validWorkflowID(receipt.IssueID, "issue_") || !validWorkflowID(receipt.RunID, "run_") ||
		receipt.CreatedAt.IsZero() || upstream == nil {
		return domain.WorkflowRunReceipt{}, invalidReply
	}

	receipt.UpstreamDeliveries, err = decodeWorkflowUpstreamDeliveries(upstream)
	if err != nil {
		return domain.WorkflowRunReceipt{}, err
	}
	return receipt, nil
}

func workflowRunReceiptFields(receipt *domain.WorkflowRunReceipt, upstream *[]json.RawMessage) map[string]any {
	return map[string]any{
		"project_id": &receipt.ProjectID, "plan_revision": &receipt.PlanRevision, "plan_digest": &receipt.PlanDigest,
		"issue_key": &receipt.IssueKey, "issue_id": &receipt.IssueID, "run_id": &receipt.RunID,
		"attempt": &receipt.Attempt, "kind": &receipt.Kind, "idempotency_key": &receipt.IdempotencyKey,
		"request_payload_sha256": &receipt.RequestPayloadSHA256, "upstream_deliveries": upstream, "created_at": &receipt.CreatedAt,
	}
}

func decodeWorkflowUpstreamDeliveries(upstream []json.RawMessage) ([]domain.WorkflowUpstreamDelivery, error) {
	deliveries := make([]domain.WorkflowUpstreamDelivery, len(upstream))
	seen := make(map[string]bool, len(upstream))
	for i, rawDelivery := range upstream {
		delivery := &deliveries[i]
		if !exactFields(rawDelivery, map[string]any{
			"issue_key": &delivery.IssueKey, "delivery_id": &delivery.DeliveryID, "delivery_digest": &delivery.Digest,
		}) || !domain.ValidRequestKey(delivery.IssueKey) || seen[delivery.IssueKey] ||
			!domain.ValidRequestKey(delivery.DeliveryID) || !domain.ValidDigest(delivery.Digest) {
			return nil, invalidReply
		}
		seen[delivery.IssueKey] = true
	}
	return deliveries, nil
}

func validWorkflowID(id, prefix string) bool {
	digest, ok := strings.CutPrefix(id, prefix)
	return ok && domain.ValidDigest(digest)
}
