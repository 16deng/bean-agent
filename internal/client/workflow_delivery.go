package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) WorkflowDelivery(ctx context.Context, projectID, deliveryID string) (domain.WorkflowDelivery, error) {
	if !domain.ValidProjectID(projectID) || !domain.ValidRequestKey(deliveryID) {
		return domain.WorkflowDelivery{}, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/deliveries/" + url.PathEscape(deliveryID)
	raw, err := c.requestWithReplyLimit(ctx, http.MethodGet, path, nil, http.StatusOK, "Bearer "+c.Token, true, nil, domain.MaxWorkflowDeliveryJSON)
	if err != nil {
		return domain.WorkflowDelivery{}, err
	}
	var d domain.WorkflowDelivery
	var patch *string
	var current *bool
	if !exactFields(raw, map[string]any{
		"project_id": &d.ProjectID, "plan_revision": &d.PlanRevision, "plan_digest": &d.PlanDigest,
		"base_commit": &d.BaseCommit, "issue_id": &d.IssueID, "issue_key": &d.IssueKey,
		"run_id": &d.RunID, "attempt": &d.Attempt, "delivery_id": &d.DeliveryID,
		"patch_text": &patch, "patch_sha256": &d.PatchSHA, "delivery_digest": &d.DeliveryDigest,
		"checks": &d.Checks, "summary": &d.Summary, "current": &current, "issue_status": &d.IssueStatus,
		"review_verdict": &d.ReviewVerdict, "accepted_at": &d.AcceptedAt,
	}) || patch == nil || current == nil {
		return domain.WorkflowDelivery{}, invalidReply
	}
	d.PatchText, d.Current = *patch, *current
	if d.Validate(projectID, deliveryID) != nil {
		return domain.WorkflowDelivery{}, invalidReply
	}
	return d, nil
}
