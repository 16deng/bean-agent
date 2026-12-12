package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/16deng/bean-agent/internal/domain"
)

// CompleteWorkflowExecute sends the exact durable completion once. Callers
// retain their local evidence until they receive a matching receipt.
func (d DeviceClient) CompleteWorkflowExecute(ctx context.Context, c domain.WorkflowExecuteCompletion) (domain.WorkflowCompletionReceipt, error) {
	if d.addr == "" || !domain.ValidDigest(d.ticket) {
		return domain.WorkflowCompletionReceipt{}, domain.InvalidDeviceTicket
	}
	_, delivery, payload, err := c.Digests()
	if err != nil {
		return domain.WorkflowCompletionReceipt{}, err
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/completion-requests/%s",
		url.PathEscape(c.ProjectID), url.PathEscape(c.RunID), c.Attempt, url.PathEscape(c.CompletionKey))
	raw, err := (Client{Addr: d.addr}).request(ctx, http.MethodPut, path, c, http.StatusOK, "Device "+d.ticket, true, nil)
	switch err {
	case nil:
	case ErrNoReply, domain.Invalid, domain.InvalidDeviceTicket, domain.Denied, domain.Missing,
		domain.Stale, domain.WrongState, domain.BadArtifact, domain.KeyConflict, domain.Unavailable:
		return domain.WorkflowCompletionReceipt{}, err
	default:
		return domain.WorkflowCompletionReceipt{}, invalidReply
	}

	deliveryID, workNoteID := c.EvidenceIDs()
	expected := domain.WorkflowCompletionReceipt{
		ProjectID: c.ProjectID, PlanRevision: c.PlanRevision, PlanDigest: c.PlanDigest,
		IssueID: c.IssueID, RunID: c.RunID, Attempt: c.Attempt, CompletionKey: c.CompletionKey,
		DeliveryID: deliveryID, WorkNoteID: workNoteID, PayloadSHA: payload, DeliveryDigest: delivery,
	}
	var receipt domain.WorkflowCompletionReceipt
	fields := map[string]any{
		"project_id": &receipt.ProjectID, "plan_revision": &receipt.PlanRevision, "plan_digest": &receipt.PlanDigest,
		"issue_id": &receipt.IssueID, "run_id": &receipt.RunID, "attempt": &receipt.Attempt,
		"completion_key": &receipt.CompletionKey, "delivery_id": &receipt.DeliveryID,
		"payload_sha256": &receipt.PayloadSHA, "delivery_digest": &receipt.DeliveryDigest,
	}
	if workNoteID != "" {
		fields["work_note_id"] = &receipt.WorkNoteID
	}
	if !exactFields(raw, fields) || receipt != expected {
		return domain.WorkflowCompletionReceipt{}, invalidReply
	}
	return receipt, nil
}
