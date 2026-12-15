package client

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) DraftWorkflowPlan(ctx context.Context, projectID string, spec domain.WorkflowPlanSpec) (domain.WorkflowPlan, error) {
	frozen, digest, err := spec.Freeze()
	if err != nil {
		return domain.WorkflowPlan{}, err
	}
	plan, err := c.requestWorkflowPlan(ctx, projectID, 0, http.MethodPost, "", frozen, http.StatusCreated)
	if err != nil {
		return domain.WorkflowPlan{}, err
	}
	if plan.Digest != digest || plan.Status != "draft" {
		return domain.WorkflowPlan{}, invalidReply
	}
	return plan, nil
}

func (c Client) WorkflowPlan(ctx context.Context, projectID string, revision int) (domain.WorkflowPlan, error) {
	if revision < 1 {
		return domain.WorkflowPlan{}, domain.Invalid
	}
	return c.requestWorkflowPlan(ctx, projectID, revision, http.MethodGet, "", nil, http.StatusOK)
}

func (c Client) ApproveWorkflowPlan(ctx context.Context, projectID string, revision int, digest string) (domain.WorkflowPlan, error) {
	if revision < 1 || !domain.ValidDigest(digest) {
		return domain.WorkflowPlan{}, domain.Invalid
	}
	plan, err := c.requestWorkflowPlan(ctx, projectID, revision, http.MethodPost, "/approve", map[string]string{"digest": digest}, http.StatusOK)
	if err != nil {
		return domain.WorkflowPlan{}, err
	}
	if plan.Digest != digest || plan.Status != "approved" {
		return domain.WorkflowPlan{}, invalidReply
	}
	return plan, nil
}

func (c Client) requestWorkflowPlan(ctx context.Context, projectID string, revision int, method, action string, payload any, status int) (domain.WorkflowPlan, error) {
	if !domain.ValidProjectID(projectID) || revision > math.MaxInt32 {
		return domain.WorkflowPlan{}, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/plans"
	if revision != 0 {
		path += "/" + strconv.Itoa(revision) + action
	}
	raw, err := c.call(ctx, method, path, payload, status)
	if err != nil {
		return domain.WorkflowPlan{}, err
	}
	var plan domain.WorkflowPlan
	if !exactFields(raw, map[string]any{
		"project_id": &plan.ProjectID, "revision": &plan.Revision, "digest": &plan.Digest, "spec": &plan.Spec,
		"status": &plan.Status, "created_by": &plan.CreatedBy, "created_at": &plan.CreatedAt,
		"approved_by": &plan.ApprovedBy, "approved_at": &plan.ApprovedAt,
	}) || plan.ProjectID != projectID || plan.Revision < 1 || plan.Revision > math.MaxInt32 || (revision != 0 && plan.Revision != revision) ||
		plan.CreatedAt.IsZero() || (plan.CreatedBy != "owner" && plan.CreatedBy != "main") {
		return domain.WorkflowPlan{}, invalidReply
	}
	switch plan.Status {
	case "draft":
		if plan.ApprovedBy != nil || plan.ApprovedAt != nil {
			return domain.WorkflowPlan{}, invalidReply
		}
	case "approved", "superseded":
		if plan.ApprovedBy == nil || *plan.ApprovedBy != "owner" || plan.ApprovedAt == nil || plan.ApprovedAt.IsZero() {
			return domain.WorkflowPlan{}, invalidReply
		}
	default:
		return domain.WorkflowPlan{}, invalidReply
	}
	frozen, digest, err := plan.Spec.Freeze()
	if err != nil || digest != plan.Digest {
		return domain.WorkflowPlan{}, invalidReply
	}
	plan.Spec = frozen
	return plan, nil
}
