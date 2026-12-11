package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) AcceptWorkflowDelivery(ctx context.Context, projectID, deliveryID, digest string) (domain.WorkflowAcceptanceReceipt, error) {
	if !domain.ValidProjectID(projectID) || !domain.ValidRequestKey(deliveryID) || !domain.ValidDigest(digest) {
		return domain.WorkflowAcceptanceReceipt{}, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/deliveries/" + url.PathEscape(deliveryID) + "/accept"
	raw, err := c.call(ctx, http.MethodPost, path, domain.WorkflowAcceptanceRequest{DeliveryDigest: digest}, http.StatusOK)
	if err != nil {
		return domain.WorkflowAcceptanceReceipt{}, err
	}
	var r domain.WorkflowAcceptanceReceipt
	if !exactFields(raw, map[string]any{
		"project_id": &r.ProjectID, "plan_revision": &r.PlanRevision, "plan_digest": &r.PlanDigest,
		"issue_id": &r.IssueID, "run_id": &r.RunID, "attempt": &r.Attempt,
		"delivery_id": &r.DeliveryID, "delivery_digest": &r.DeliveryDigest,
		"accepted_by": &r.AcceptedBy, "accepted_at": &r.AcceptedAt,
	}) || r.Validate(projectID, deliveryID, digest) != nil {
		return domain.WorkflowAcceptanceReceipt{}, invalidReply
	}
	return r, nil
}
