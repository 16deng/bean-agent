package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) RegisterProject(ctx context.Context, reg domain.ProjectRegistration) (domain.Project, error) {
	var out domain.Project
	raw, err := c.call(ctx, http.MethodPost, "/v1/projects", reg, http.StatusCreated)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil || !domain.ValidProjectID(out.ID) {
		return domain.Project{}, invalidReply
	}
	return out, nil
}

func (c Client) Project(ctx context.Context, id string) (domain.Project, error) {
	return c.project(ctx, id, "")
}

func (c Client) ProjectRegistrationReceipt(ctx context.Context, id string) (domain.Project, error) {
	return c.project(ctx, id, "/registration")
}

func (c Client) project(ctx context.Context, id, suffix string) (domain.Project, error) {
	var out domain.Project
	if !domain.ValidProjectID(id) {
		return out, domain.Invalid
	}
	raw, err := c.call(ctx, http.MethodGet, "/v1/projects/"+url.PathEscape(id)+suffix, nil, http.StatusOK)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ID != id {
		return domain.Project{}, invalidReply
	}
	return out, nil
}

func (c Client) ListProjects(ctx context.Context) ([]domain.Project, error) {
	raw, err := c.call(ctx, http.MethodGet, "/v1/projects", nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var reply struct {
		Projects []domain.Project `json:"projects"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil || reply.Projects == nil {
		return nil, invalidReply
	}
	return reply.Projects, nil
}
