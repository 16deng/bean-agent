package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) registerWorkflowSessions(mux *http.ServeMux) {
	mux.HandleFunc("GET /v2/projects/{project_id}/sessions", h.auth(http.StatusOK, h.listWorkflowSessions))
}

// listWorkflowSessions returns bounded agent status metadata for the owner.
func (h handler) listWorkflowSessions(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	projectID := r.PathValue("project_id")
	if !domain.ValidProjectID(projectID) {
		return nil, domain.Invalid
	}
	if _, err := h.store.Project(r.Context(), projectID); err != nil {
		return nil, err
	}
	return h.store.ListWorkflowRunStatuses(r.Context(), projectID, domain.MaxWorkflowRunStatuses)
}
