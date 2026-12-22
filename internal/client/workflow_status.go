package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// ListWorkflowRunStatuses reads recent agent status metadata for a project.
func (c Client) ListWorkflowRunStatuses(ctx context.Context, projectID string) ([]domain.WorkflowRunStatusView, error) {
	if !domain.ValidProjectID(projectID) {
		return nil, domain.Invalid
	}
	path := "/v2/projects/" + url.PathEscape(projectID) + "/sessions"
	raw, err := c.call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var items []json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &items) != nil || items == nil || len(items) > domain.MaxWorkflowRunStatuses {
		return nil, invalidReply
	}
	statuses := make([]domain.WorkflowRunStatusView, len(items))
	seen := make(map[string]bool, len(items))
	for i, raw := range items {
		view := &statuses[i]
		if !exactFields(raw, map[string]any{
			"project_id": &view.ProjectID, "run_id": &view.RunID, "attempt": &view.Attempt,
			"agent_state": &view.AgentState, "state_source": &view.StateSource, "summary": &view.Summary,
			"attach_session": &view.AttachSession, "device": &view.Device, "rows": &view.Rows, "cols": &view.Cols, "updated_at": &view.UpdatedAt,
		}) || view.Validate(projectID) != nil || seen[view.RunID] {
			return nil, invalidReply
		}
		seen[view.RunID] = true
	}
	return statuses, nil
}
