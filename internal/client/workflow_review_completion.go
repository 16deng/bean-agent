package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/16deng/bean-agent/internal/domain"
)

func (d DeviceClient) CompleteWorkflowReview(ctx context.Context, completion domain.WorkflowReviewCompletion) (domain.WorkflowReviewCompletionReceipt, error) {
	if d.addr == "" || !domain.ValidDigest(d.ticket) {
		return domain.WorkflowReviewCompletionReceipt{}, domain.InvalidDeviceTicket
	}
	payload, err := completion.Digest()
	if err != nil {
		return domain.WorkflowReviewCompletionReceipt{}, err
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/review-completion-requests/%s",
		url.PathEscape(completion.ProjectID), url.PathEscape(completion.RunID), completion.Attempt, url.PathEscape(completion.CompletionKey))
	raw, err := (Client{Addr: d.addr}).request(ctx, http.MethodPut, path, completion, http.StatusOK, "Device "+d.ticket, true, nil)
	switch err {
	case nil:
	case ErrNoReply, domain.Invalid, domain.InvalidDeviceTicket, domain.Denied, domain.Missing,
		domain.Stale, domain.WrongState, domain.BadArtifact, domain.KeyConflict, domain.Unavailable:
		return domain.WorkflowReviewCompletionReceipt{}, err
	default:
		return domain.WorkflowReviewCompletionReceipt{}, invalidReply
	}
	var receipt domain.WorkflowReviewCompletionReceipt
	var archived *bool
	if !exactFields(raw, map[string]any{
		"project_id": &receipt.ProjectID, "plan_revision": &receipt.PlanRevision, "plan_digest": &receipt.PlanDigest,
		"issue_id": &receipt.IssueID, "run_id": &receipt.RunID, "attempt": &receipt.Attempt, "completion_key": &receipt.CompletionKey,
		"delivery_id": &receipt.DeliveryID, "delivery_digest": &receipt.DeliveryDigest, "verdict": &receipt.Verdict,
		"payload_sha256": &receipt.PayloadSHA, "archived": &archived, "recorded_at": &receipt.RecordedAt,
	}) || receipt.ProjectID != completion.ProjectID || receipt.PlanRevision != completion.PlanRevision ||
		receipt.PlanDigest != completion.PlanDigest || receipt.IssueID != completion.IssueID || receipt.RunID != completion.RunID ||
		receipt.Attempt != completion.Attempt || receipt.CompletionKey != completion.CompletionKey || receipt.DeliveryID != completion.DeliveryID ||
		receipt.DeliveryDigest != completion.DeliveryDigest || receipt.Verdict != completion.Verdict ||
		receipt.PayloadSHA != payload || archived == nil || receipt.RecordedAt.IsZero() {
		return domain.WorkflowReviewCompletionReceipt{}, invalidReply
	}
	receipt.Archived = *archived
	return receipt, nil
}
