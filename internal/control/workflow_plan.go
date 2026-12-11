package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) registerWorkflowPlans(mux *http.ServeMux) {
	mux.HandleFunc("POST /v2/projects/{project_id}/plans", h.auth(http.StatusCreated, h.draftWorkflowPlan))
	mux.HandleFunc("GET /v2/projects/{project_id}/plans/{revision}", h.auth(http.StatusOK, h.workflowPlan))
	mux.HandleFunc("POST /v2/projects/{project_id}/plans/{revision}/approve", h.auth(http.StatusOK, h.approveWorkflowPlan))
	mux.HandleFunc("POST /v2/projects/{project_id}/plans/{revision}/combination-evidence/{evidence_digest}/accept", h.auth(http.StatusOK, h.acceptWorkflowCombination))
}

func (h handler) draftWorkflowPlan(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	var spec domain.WorkflowPlanSpec
	if err := input(w, r, &spec); err != nil {
		return nil, err
	}
	return h.store.DraftWorkflowPlan(r.Context(), actor, r.PathValue("project_id"), spec)
}

func (h handler) workflowPlan(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	revision, err := postgres.Revision(r.PathValue("revision"))
	if err != nil {
		return nil, err
	}
	return h.store.WorkflowPlan(r.Context(), actor, r.PathValue("project_id"), revision)
}

func (h handler) approveWorkflowPlan(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	revision, err := postgres.Revision(r.PathValue("revision"))
	if err != nil {
		return nil, err
	}
	var approval struct {
		Digest string `json:"digest"`
	}
	if err := input(w, r, &approval); err != nil || !domain.ValidDigest(approval.Digest) {
		return nil, domain.Invalid
	}
	return h.store.ApproveWorkflowPlan(r.Context(), actor, r.PathValue("project_id"), revision, approval.Digest)
}
