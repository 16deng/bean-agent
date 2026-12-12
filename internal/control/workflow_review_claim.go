package control

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) claimWorkflowReview(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	var request domain.WorkflowReviewClaimRequest
	route, err := h.workflowReviewInput(w, r, "review-claim", &request)
	if err != nil {
		return nil, err
	}
	request.RunID, request.Attempt = route.runID, route.attempt
	return h.store.ClaimWorkflowReview(r.Context(), route.ticket, route.projectID, request, h.admitWorkflow)
}

func (h handler) startWorkflowReview(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	var request domain.WorkflowReviewStartRequest
	route, err := h.workflowReviewInput(w, r, "review-start", &request)
	if err != nil {
		return nil, err
	}
	request.Claim.RunID, request.Claim.Attempt = route.runID, route.attempt
	return h.store.StartWorkflowReview(r.Context(), route.ticket, route.projectID, request, h.admitWorkflow)
}

func (h handler) heartbeatWorkflowReview(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	var request domain.WorkflowReviewStartRequest
	route, err := h.workflowReviewInput(w, r, "review-heartbeat", &request)
	if err != nil {
		return nil, err
	}
	request.Claim.RunID, request.Claim.Attempt = route.runID, route.attempt
	return h.store.HeartbeatWorkflowReview(r.Context(), route.ticket, route.projectID, request, h.admitWorkflow)
}

type workflowReviewRoute struct {
	ticket    string
	projectID string
	runID     string
	attempt   int
}

func (h handler) workflowReviewInput(w http.ResponseWriter, r *http.Request, action string, request any) (workflowReviewRoute, error) {
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Device ")
	if !ok || h.admitWorkflow == nil {
		return workflowReviewRoute{}, domain.Denied
	}
	projectID, runID := r.PathValue("project_id"), r.PathValue("run_id")
	attempt, err := postgres.Revision(r.PathValue("attempt"))
	if err != nil || r.URL.EscapedPath() != fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/%s", projectID, runID, attempt, action) {
		return workflowReviewRoute{}, domain.Invalid
	}
	if err := input(w, r, request); err != nil {
		return workflowReviewRoute{}, err
	}
	return workflowReviewRoute{ticket: ticket, projectID: projectID, runID: runID, attempt: attempt}, nil
}
