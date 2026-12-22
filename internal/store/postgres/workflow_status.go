package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
)

// ListWorkflowRunStatuses returns recent reported execute agent statuses for a
// project, newest first. Only bounded metadata is stored and returned.
func (s *Store) ListWorkflowRunStatuses(ctx context.Context, projectID string, limit int) ([]domain.WorkflowRunStatusView, error) {
	if !domain.ValidProjectID(projectID) {
		return nil, domain.Invalid
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > domain.MaxWorkflowRunStatuses {
		limit = domain.MaxWorkflowRunStatuses
	}
	rows, err := s.Pool.Query(ctx, `SELECT $1::text, r.run_id, r.attempt, st.agent_state, st.state_source,
			st.summary, st.attach_session, COALESCE(split_part(r.worker_device, ':', 1), ''), st.pty_rows, st.pty_cols, st.updated_at
		FROM bean_v2_run_status st
		JOIN bean_v2_runs r ON r.run_id = st.run_id
		JOIN bean_v2_issues i ON i.issue_id = r.issue_id
		WHERE i.project_id = $1
		ORDER BY st.updated_at DESC, r.run_id ASC
		LIMIT $2`, projectID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.WorkflowRunStatusView, 0)
	for rows.Next() {
		var v domain.WorkflowRunStatusView
		if err := rows.Scan(&v.ProjectID, &v.RunID, &v.Attempt, &v.AgentState, &v.StateSource,
			&v.Summary, &v.AttachSession, &v.Device, &v.Rows, &v.Cols, &v.UpdatedAt); err != nil {
			return nil, err
		}
		v.UpdatedAt = v.UpdatedAt.UTC()
		if err := v.Validate(projectID); err != nil {
			return nil, domain.BadArtifact
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
