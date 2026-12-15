package control

import (
	"net/http"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) listWorkflowEligibleRuns(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Device ")
	if !ok || h.admitWorkflow == nil {
		return nil, domain.Denied
	}
	projectID := r.PathValue("project_id")
	if !domain.ValidProjectID(projectID) || r.URL.EscapedPath() != "/v2/projects/"+projectID+"/eligible-runs" {
		return nil, domain.Invalid
	}
	var request domain.WorkflowEligibleRunsRequest
	if err := input(w, r, &request); err != nil {
		return nil, err
	}
	return h.store.ListWorkflowEligibleRuns(r.Context(), ticket, projectID, request, h.admitWorkflow)
}
