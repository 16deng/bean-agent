package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

func (d DeviceClient) ClaimWorkflowRun(ctx context.Context, projectID string, request domain.WorkflowClaimRequest) (domain.WorkflowClaimReceipt, error) {
	if !domain.ValidProjectID(projectID) {
		return domain.WorkflowClaimReceipt{}, domain.Invalid
	}
	if err := request.Validate(); err != nil {
		return domain.WorkflowClaimReceipt{}, err
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/runs/" + url.PathEscape(request.RunID) + "/claim"
	raw, err := d.call(ctx, http.MethodPut, path, request, http.StatusOK)
	if err != nil {
		return domain.WorkflowClaimReceipt{}, err
	}

	var receipt domain.WorkflowClaimReceipt
	var upstream []json.RawMessage
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{
		"project_id": &receipt.ProjectID, "plan_revision": &receipt.PlanRevision, "plan_digest": &receipt.PlanDigest,
		"run_id": &receipt.RunID, "attempt": &receipt.Attempt, "issue_id": &receipt.IssueID, "issue_key": &receipt.IssueKey,
		"kind": &receipt.Kind, "device": &receipt.Device, "generation": &receipt.Generation,
		"harness": &receipt.Harness, "status": &receipt.Status, "base_commit": &receipt.BaseCommit,
		"write_paths": &receipt.WritePaths, "upstream_deliveries": &upstream,
	}) || upstream == nil || receipt.Device == d.ticket || receipt.Generation == d.ticket {
		return domain.WorkflowClaimReceipt{}, invalidReply
	}
	receipt.UpstreamDeliveries = make([]domain.WorkflowUpstreamDelivery, len(upstream))
	for i, rawDelivery := range upstream {
		delivery := &receipt.UpstreamDeliveries[i]
		if !exactFields(rawDelivery, map[string]any{
			"issue_key": &delivery.IssueKey, "delivery_id": &delivery.DeliveryID, "delivery_digest": &delivery.Digest,
		}) {
			return domain.WorkflowClaimReceipt{}, invalidReply
		}
	}
	if receipt.Validate(projectID, request) != nil {
		return domain.WorkflowClaimReceipt{}, invalidReply
	}
	return receipt, nil
}
