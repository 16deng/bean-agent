package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

func decodeRuntime(raw []byte) (domain.Runtime, error) {
	var out domain.Runtime
	if !utf8.Valid(raw) || json.Unmarshal(raw, &out) != nil || out.Validate() != nil {
		return domain.Runtime{}, invalidReply
	}
	return out, nil
}

func decodeSkill(raw []byte) (domain.Skill, error) {
	var out domain.Skill
	if !utf8.Valid(raw) || json.Unmarshal(raw, &out) != nil || out.Validate() != nil {
		return domain.Skill{}, invalidReply
	}
	return out, nil
}

func decodeAgent(raw []byte) (domain.Agent, error) {
	var out domain.Agent
	if !utf8.Valid(raw) || json.Unmarshal(raw, &out) != nil || out.Validate() != nil {
		return domain.Agent{}, invalidReply
	}
	return out, nil
}

// ReportRuntime registers or refreshes one Runtime with this Device ticket.
func (d DeviceClient) ReportRuntime(ctx context.Context, runtimeID string, report domain.RuntimeReport) (domain.Runtime, error) {
	if !domain.ValidRuntimeID(runtimeID) {
		return domain.Runtime{}, domain.Invalid
	}
	normalized, err := report.Normalize()
	if err != nil {
		return domain.Runtime{}, err
	}
	path := "/v2/runtimes/" + url.PathEscape(runtimeID)
	raw, err := d.call(ctx, http.MethodPut, path, normalized, http.StatusOK)
	if err != nil {
		return domain.Runtime{}, err
	}
	out, err := decodeRuntime(raw)
	if err != nil || out.RuntimeID != runtimeID {
		return domain.Runtime{}, invalidReply
	}
	return out, nil
}

// SetRuntimeStatus lets the owner disable or enable one Runtime.
func (c Client) SetRuntimeStatus(ctx context.Context, runtimeID, status string) (domain.Runtime, error) {
	if !domain.ValidRuntimeID(runtimeID) ||
		(status != domain.RuntimeStatusDisabled && status != domain.RuntimeStatusOnline) {
		return domain.Runtime{}, domain.Invalid
	}
	path := "/v2/runtimes/" + url.PathEscape(runtimeID) + "/status"
	raw, err := c.call(ctx, http.MethodPatch, path, map[string]string{"status": status}, http.StatusOK)
	if err != nil {
		return domain.Runtime{}, err
	}
	out, err := decodeRuntime(raw)
	if err != nil || out.RuntimeID != runtimeID {
		return domain.Runtime{}, invalidReply
	}
	return out, nil
}

// ListRuntimes returns all Runtimes with their projected status.
func (c Client) ListRuntimes(ctx context.Context) ([]domain.Runtime, error) {
	raw, err := c.call(ctx, http.MethodGet, "/v2/runtimes", nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var reply struct {
		Runtimes []domain.Runtime `json:"runtimes"`
	}
	if !utf8.Valid(raw) || json.Unmarshal(raw, &reply) != nil || reply.Runtimes == nil {
		return nil, invalidReply
	}
	for _, runtime := range reply.Runtimes {
		if runtime.Validate() != nil {
			return nil, invalidReply
		}
	}
	return reply.Runtimes, nil
}

// PutSkill creates or replaces a Skill package.
func (c Client) PutSkill(ctx context.Context, skillID string, write domain.SkillWrite) (domain.Skill, error) {
	if !domain.ValidSkillID(skillID) {
		return domain.Skill{}, domain.Invalid
	}
	if _, _, err := write.Normalize(); err != nil {
		return domain.Skill{}, err
	}
	path := "/v2/skills/" + url.PathEscape(skillID)
	raw, err := c.call(ctx, http.MethodPut, path, write, http.StatusOK)
	if err != nil {
		return domain.Skill{}, err
	}
	out, err := decodeSkill(raw)
	if err != nil || out.SkillID != skillID {
		return domain.Skill{}, invalidReply
	}
	return out, nil
}

// DeleteSkill removes an unreferenced Skill.
func (c Client) DeleteSkill(ctx context.Context, skillID string) error {
	if !domain.ValidSkillID(skillID) {
		return domain.Invalid
	}
	path := "/v2/skills/" + url.PathEscape(skillID)
	raw, err := c.call(ctx, http.MethodDelete, path, nil, http.StatusOK)
	if err != nil {
		return err
	}
	var deleted bool
	if !exactFields(raw, map[string]any{"deleted": &deleted}) || !deleted {
		return invalidReply
	}
	return nil
}

// GetSkill returns one Skill package.
func (c Client) GetSkill(ctx context.Context, skillID string) (domain.Skill, error) {
	if !domain.ValidSkillID(skillID) {
		return domain.Skill{}, domain.Invalid
	}
	path := "/v2/skills/" + url.PathEscape(skillID)
	raw, err := c.call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return domain.Skill{}, err
	}
	out, err := decodeSkill(raw)
	if err != nil || out.SkillID != skillID {
		return domain.Skill{}, invalidReply
	}
	return out, nil
}

// ListSkills returns all Skill packages ordered by skill_id.
func (c Client) ListSkills(ctx context.Context) ([]domain.Skill, error) {
	raw, err := c.call(ctx, http.MethodGet, "/v2/skills", nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var reply struct {
		Skills []domain.Skill `json:"skills"`
	}
	if !utf8.Valid(raw) || json.Unmarshal(raw, &reply) != nil || reply.Skills == nil {
		return nil, invalidReply
	}
	for _, skill := range reply.Skills {
		if skill.Validate() != nil {
			return nil, invalidReply
		}
	}
	return reply.Skills, nil
}

// PutAgent creates or replaces a named Agent and its ordered Skill mounts.
func (c Client) PutAgent(ctx context.Context, agentID string, write domain.AgentWrite) (domain.Agent, error) {
	if !domain.ValidAgentID(agentID) {
		return domain.Agent{}, domain.Invalid
	}
	if _, err := write.Normalize(); err != nil {
		return domain.Agent{}, err
	}
	path := "/v2/agents/" + url.PathEscape(agentID)
	raw, err := c.call(ctx, http.MethodPut, path, write, http.StatusOK)
	if err != nil {
		return domain.Agent{}, err
	}
	out, err := decodeAgent(raw)
	if err != nil || out.AgentID != agentID {
		return domain.Agent{}, invalidReply
	}
	return out, nil
}

// DeleteAgent removes an Agent that no Issue or Run references.
func (c Client) DeleteAgent(ctx context.Context, agentID string) error {
	if !domain.ValidAgentID(agentID) {
		return domain.Invalid
	}
	path := "/v2/agents/" + url.PathEscape(agentID)
	raw, err := c.call(ctx, http.MethodDelete, path, nil, http.StatusOK)
	if err != nil {
		return err
	}
	var deleted bool
	if !exactFields(raw, map[string]any{"deleted": &deleted}) || !deleted {
		return invalidReply
	}
	return nil
}

// GetAgent returns one Agent with runtime status and Skill summaries.
func (c Client) GetAgent(ctx context.Context, agentID string) (domain.Agent, error) {
	if !domain.ValidAgentID(agentID) {
		return domain.Agent{}, domain.Invalid
	}
	path := "/v2/agents/" + url.PathEscape(agentID)
	raw, err := c.call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return domain.Agent{}, err
	}
	out, err := decodeAgent(raw)
	if err != nil || out.AgentID != agentID {
		return domain.Agent{}, invalidReply
	}
	return out, nil
}

// ListAgents returns all Agents ordered by agent_id.
func (c Client) ListAgents(ctx context.Context) ([]domain.Agent, error) {
	raw, err := c.call(ctx, http.MethodGet, "/v2/agents", nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var reply struct {
		Agents []domain.Agent `json:"agents"`
	}
	if !utf8.Valid(raw) || json.Unmarshal(raw, &reply) != nil || reply.Agents == nil {
		return nil, invalidReply
	}
	for _, agent := range reply.Agents {
		if agent.Validate() != nil {
			return nil, invalidReply
		}
	}
	return reply.Agents, nil
}
