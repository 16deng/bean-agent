package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) registerProjects(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/projects", h.auth(201, h.registerProject))
	mux.HandleFunc("GET /v1/projects", h.auth(200, h.listProjects))
	mux.HandleFunc("GET /v1/projects/{id}", h.auth(200, h.getProject))
	mux.HandleFunc("GET /v1/projects/{id}/registration", h.auth(200, h.getProjectRegistration))
}

func (h handler) registerProject(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var reg domain.ProjectRegistration
	if err := input(w, r, &reg); err != nil {
		return nil, err
	}
	return h.store.RegisterProject(r.Context(), actor, reg)
}

func (h handler) listProjects(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	projects, err := h.store.ListProjects(r.Context())
	if err != nil {
		return nil, err
	}
	return map[string]any{"projects": projects}, nil
}

func (h handler) getProject(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	return h.store.Project(r.Context(), r.PathValue("id"))
}

func (h handler) getProjectRegistration(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	return h.getProject(w, r, actor)
}
