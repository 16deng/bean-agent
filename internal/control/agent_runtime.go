package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) registerAgentRuntime(mux *http.ServeMux) {
	mux.HandleFunc("PUT /v2/runtimes/{runtime_id}", h.deviceRoute(http.StatusOK, h.putRuntime))
	mux.HandleFunc("PATCH /v2/runtimes/{runtime_id}/status", h.auth(http.StatusOK, h.patchRuntimeStatus))
	mux.HandleFunc("GET /v2/runtimes", h.auth(http.StatusOK, h.listRuntimes))

	mux.HandleFunc("PUT /v2/skills/{skill_id}", h.auth(http.StatusOK, h.putSkill))
	mux.HandleFunc("DELETE /v2/skills/{skill_id}", h.auth(http.StatusOK, h.deleteSkill))
	mux.HandleFunc("GET /v2/skills", h.auth(http.StatusOK, h.listSkills))
	mux.HandleFunc("GET /v2/skills/{skill_id}", h.auth(http.StatusOK, h.getSkill))

	mux.HandleFunc("PUT /v2/agents/{agent_id}", h.auth(http.StatusOK, h.putAgent))
	mux.HandleFunc("DELETE /v2/agents/{agent_id}", h.auth(http.StatusOK, h.deleteAgent))
	mux.HandleFunc("GET /v2/agents", h.auth(http.StatusOK, h.listAgents))
	mux.HandleFunc("GET /v2/agents/{agent_id}", h.auth(http.StatusOK, h.getAgent))
}

func (h handler) putRuntime(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	ticket := deviceTicketFromRequest(r)
	if ticket == "" {
		return nil, domain.InvalidDeviceTicket
	}
	var report domain.RuntimeReport
	if err := limitedInput(w, r, &report, domain.MaxRuntimeInputBytes); err != nil {
		return nil, err
	}
	return h.store.PutRuntime(r.Context(), ticket, r.PathValue("runtime_id"), report)
}

func (h handler) patchRuntimeStatus(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := input(w, r, &body); err != nil {
		return nil, err
	}
	return h.store.SetRuntimeStatus(r.Context(), actor, r.PathValue("runtime_id"), body.Status)
}

func (h handler) listRuntimes(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	list, err := h.store.ListRuntimes(r.Context(), actor)
	if err != nil {
		return nil, err
	}
	return map[string]any{"runtimes": list}, nil
}

func (h handler) putSkill(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var write domain.SkillWrite
	if err := limitedInput(w, r, &write, domain.MaxSkillInputBytes); err != nil {
		return nil, err
	}
	return h.store.PutSkill(r.Context(), actor, r.PathValue("skill_id"), write)
}

func (h handler) deleteSkill(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	if err := h.store.DeleteSkill(r.Context(), actor, r.PathValue("skill_id")); err != nil {
		return nil, err
	}
	return map[string]bool{"deleted": true}, nil
}

func (h handler) getSkill(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	return h.store.GetSkill(r.Context(), actor, r.PathValue("skill_id"))
}

func (h handler) listSkills(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	list, err := h.store.ListSkills(r.Context(), actor)
	if err != nil {
		return nil, err
	}
	return map[string]any{"skills": list}, nil
}

func (h handler) putAgent(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var write domain.AgentWrite
	if err := limitedInput(w, r, &write, domain.MaxAgentInputBytes); err != nil {
		return nil, err
	}
	return h.store.PutAgent(r.Context(), actor, r.PathValue("agent_id"), write)
}

func (h handler) deleteAgent(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	if err := h.store.DeleteAgent(r.Context(), actor, r.PathValue("agent_id")); err != nil {
		return nil, err
	}
	return map[string]bool{"deleted": true}, nil
}

func (h handler) getAgent(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	return h.store.GetAgent(r.Context(), actor, r.PathValue("agent_id"))
}

func (h handler) listAgents(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	list, err := h.store.ListAgents(r.Context(), actor)
	if err != nil {
		return nil, err
	}
	return map[string]any{"agents": list}, nil
}
