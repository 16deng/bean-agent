package control

import (
	"net/http"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) retryWorkflowExecute(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	projectID, runID := r.PathValue("project_id"), r.PathValue("run_id")
	attempt, err := postgres.Revision(r.PathValue("attempt"))
	if err != nil || !domain.ValidProjectID(projectID) || !domain.ValidRequestKey(runID) ||
		r.URL.EscapedPath() != "/v2/projects/"+projectID+"/runs/"+runID+"/attempts/"+strconv.Itoa(attempt)+"/execute-retry" {
		return nil, domain.Invalid
	}
	var request domain.WorkflowExecuteRetryRequest
	if err := input(w, r, &request); err != nil {
		return nil, err
	}
	request.PreviousRunID, request.PreviousAttempt = runID, attempt
	return h.store.RetryWorkflowExecute(r.Context(), actor, projectID, request)
}
