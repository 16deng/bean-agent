package control

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) registerSteers(mux *http.ServeMux) {
	mux.HandleFunc("POST /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/steers", h.auth(http.StatusOK, h.createRunSteer))
	mux.HandleFunc("GET /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/steers", h.auth(http.StatusOK, h.listRunSteers))
	mux.HandleFunc("POST /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/steers/pending", h.route(http.StatusOK, true, h.pendingRunSteers))
	mux.HandleFunc("PUT /v2/projects/{project_id}/runs/{run_id}/attempts/{attempt}/steers/{steer_id}/state", h.route(http.StatusOK, true, h.reportRunSteerState))
}

func parseSteerAttempt(raw string) (int, error) {
	attempt, err := postgres.Revision(raw)
	if err != nil || strconv.Itoa(attempt) != raw {
		return 0, domain.Invalid
	}
	return attempt, nil
}

func (h handler) createRunSteer(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	attempt, err := parseSteerAttempt(r.PathValue("attempt"))
	if err != nil {
		return nil, err
	}
	var req domain.SteerCreateRequest
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	return h.store.CreateRunSteer(r.Context(), actor, r.PathValue("project_id"), r.PathValue("run_id"), attempt, req, nowUTC())
}

func (h handler) listRunSteers(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	attempt, err := parseSteerAttempt(r.PathValue("attempt"))
	if err != nil {
		return nil, err
	}
	return h.store.ListRunSteers(r.Context(), actor, r.PathValue("project_id"), r.PathValue("run_id"), attempt)
}

func (h handler) pendingRunSteers(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	ticket, request, err := h.workflowExecutionInput(w, r)
	if err != nil {
		return nil, err
	}
	return h.store.PendingRunSteers(r.Context(), ticket, r.PathValue("project_id"), request, h.admitWorkflow)
}

type runSteerStateInput struct {
	Revision       int    `json:"revision"`
	Digest         string `json:"digest"`
	Harness        string `json:"harness"`
	BaseCommit     string `json:"base_commit"`
	Status         string `json:"status"`
	FallbackReason string `json:"fallback_reason,omitempty"`
}

func (h handler) reportRunSteerState(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Device ")
	if !ok || h.admitWorkflow == nil {
		return nil, domain.Denied
	}
	attempt, err := parseSteerAttempt(r.PathValue("attempt"))
	if err != nil {
		return nil, err
	}
	rawSteerID := r.PathValue("steer_id")
	steerID, err := strconv.ParseInt(rawSteerID, 10, 64)
	if err != nil || steerID < 1 || strconv.FormatInt(steerID, 10) != rawSteerID {
		return nil, domain.Invalid
	}
	var body runSteerStateInput
	if err := input(w, r, &body); err != nil {
		return nil, err
	}
	request := domain.WorkflowStartRequest{
		RunID: r.PathValue("run_id"), Attempt: attempt, Revision: body.Revision,
		Digest: body.Digest, Harness: body.Harness, BaseCommit: body.BaseCommit,
	}
	state := domain.SteerStateRequest{Status: body.Status, FallbackReason: body.FallbackReason}
	return h.store.ReportRunSteerState(r.Context(), ticket, r.PathValue("project_id"), request, steerID, state, nowUTC(), h.admitWorkflow)
}
