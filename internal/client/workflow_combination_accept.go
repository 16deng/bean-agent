package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) AcceptWorkflowCombination(ctx context.Context, request domain.WorkflowCombinationAcceptRequest) (domain.WorkflowCombinationAcceptance, error) {
	if err := request.Validate(); err != nil {
		return domain.WorkflowCombinationAcceptance{}, err
	}
	path := "/v2/projects/" + url.PathEscape(request.ProjectID) + "/plans/" + strconv.Itoa(request.PlanRevision) +
		"/combination-evidence/" + request.EvidenceDigest + "/accept"
	raw, err := c.call(ctx, http.MethodPost, path, domain.WorkflowCombinationAcceptPayload{
		PlanDigest: request.PlanDigest, CombinedPatchSHA256: request.CombinedPatchSHA256,
	}, http.StatusOK)
	if err != nil {
		return domain.WorkflowCombinationAcceptance{}, err
	}
	var receipt domain.WorkflowCombinationAcceptance
	if !exactFields(raw, map[string]any{
		"project_id": &receipt.ProjectID, "plan_revision": &receipt.PlanRevision, "plan_digest": &receipt.PlanDigest,
		"combined_patch_sha256": &receipt.CombinedPatchSHA256, "evidence_digest": &receipt.EvidenceDigest,
		"accepted_by": &receipt.AcceptedBy, "accepted_at": &receipt.AcceptedAt,
	}) || receipt.WorkflowCombinationAcceptRequest != request || receipt.AcceptedBy != "owner" || receipt.AcceptedAt.IsZero() {
		return domain.WorkflowCombinationAcceptance{}, invalidReply
	}
	return receipt, nil
}
