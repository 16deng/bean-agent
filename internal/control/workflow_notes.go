package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) registerWorkflowNotes(mux *http.ServeMux) {
	mux.HandleFunc("PUT /v2/projects/{project_id}/notes/{alias}", h.auth(http.StatusOK, h.publishWorkflowNote))
	mux.HandleFunc("PUT /v2/projects/{project_id}/notes/{alias}/qbase-import", h.auth(http.StatusOK, h.importWorkflowQBaseNote))
	mux.HandleFunc("GET /v2/projects/{project_id}/notes", h.auth(http.StatusOK, h.searchWorkflowNotes))
	mux.HandleFunc("GET /v2/projects/{project_id}/notes/{alias}/versions/{version}", h.auth(http.StatusOK, h.workflowNote))
	mux.HandleFunc("GET /v2/projects/{project_id}/notes/{alias}/versions/{version}/qbase-source", h.auth(http.StatusOK, h.workflowNoteQBaseSource))
}

func (h handler) publishWorkflowNote(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var save domain.ProjectMarkdownSave
	if err := input(w, r, &save); err != nil {
		return nil, err
	}
	return h.store.PublishWorkflowNote(r.Context(), actor, r.PathValue("project_id"), r.PathValue("alias"), save)
}

func (h handler) searchWorkflowNotes(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	params := r.URL.Query()
	q := domain.ProjectMarkdownSearch{Query: params.Get("query"), After: params.Get("after")}
	return h.store.SearchWorkflowNotes(r.Context(), actor, r.PathValue("project_id"), q)
}

func (h handler) workflowNote(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	version, err := postgres.Revision(r.PathValue("version"))
	if err != nil {
		return nil, err
	}
	return h.store.WorkflowNote(r.Context(), actor, r.PathValue("project_id"), r.PathValue("alias"), version)
}

func (h handler) importWorkflowQBaseNote(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var req domain.WorkflowQBaseNoteImport
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	return h.store.ImportWorkflowQBaseNote(r.Context(), actor, r.PathValue("project_id"), r.PathValue("alias"), req)
}

func (h handler) workflowNoteQBaseSource(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" && actor != "main" {
		return nil, domain.Denied
	}
	version, err := postgres.Revision(r.PathValue("version"))
	if err != nil {
		return nil, err
	}
	return h.store.WorkflowNoteQBaseSource(r.Context(), actor, r.PathValue("project_id"), r.PathValue("alias"), version)
}
