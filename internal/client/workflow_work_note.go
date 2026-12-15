package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) AcceptedWorkflowWorkNote(ctx context.Context, projectID, deliveryID, digest string) (domain.WorkflowWorkNote, error) {
	if !domain.ValidProjectID(projectID) || !domain.ValidRequestKey(deliveryID) || !domain.ValidDigest(digest) {
		return domain.WorkflowWorkNote{}, domain.Invalid
	}
	query := url.Values{"delivery_digest": {digest}}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/deliveries/" + url.PathEscape(deliveryID) + "/work-note?" + query.Encode()
	raw, err := c.call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return domain.WorkflowWorkNote{}, err
	}
	var n domain.WorkflowWorkNote
	if !exactFields(raw, map[string]any{
		"project_id": &n.ProjectID, "delivery_id": &n.DeliveryID, "delivery_digest": &n.DeliveryDigest,
		"note_id": &n.NoteID, "run_id": &n.RunID, "body": &n.Body, "body_sha256": &n.BodySHA,
	}) || n.Validate(projectID, deliveryID, digest) != nil {
		return domain.WorkflowWorkNote{}, invalidReply
	}
	return n, nil
}
