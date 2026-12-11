package control

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) claimWorkflowReview(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Device ")
	if !ok || h.admitWorkflow == nil {
		return nil, domain.Denied
	}
	projectID, runID := r.PathValue("project_id"), r.PathValue("run_id")
	attempt, err := postgres.Revision(r.PathValue("attempt"))
	if err != nil || r.URL.EscapedPath() != fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/review-claim", projectID, runID, attempt) {
		return nil, domain.Invalid
	}
	var request domain.WorkflowReviewClaimRequest
	if err := input(w, r, &request); err != nil {
		return nil, err
	}
	request.RunID, request.Attempt = runID, attempt
	return h.store.ClaimWorkflowReview(r.Context(), ticket, projectID, request, h.admitWorkflow)
}
