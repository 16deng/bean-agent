package domain

import "math"

type WorkflowStartRequest struct {
	RunID      string `json:"-"`
	Attempt    int    `json:"-"`
	Revision   int    `json:"revision"`
	Digest     string `json:"digest"`
	Harness    string `json:"harness"`
	BaseCommit string `json:"base_commit"`

	// Optional agent status metadata reported on execute heartbeats.
	AgentState    string `json:"agent_state,omitempty"`
	StateSource   string `json:"state_source,omitempty"`
	StateSummary  string `json:"summary,omitempty"`
	AttachSession string `json:"attach_session,omitempty"`
	Rows          int    `json:"rows,omitempty"`
	Cols          int    `json:"cols,omitempty"`
}

func (r *WorkflowStartRequest) UnmarshalJSON(raw []byte) error {
	var request WorkflowStartRequest
	if err := decodeWorkflowFieldsWithOptional(raw,
		map[string]any{
			"revision": &request.Revision, "digest": &request.Digest, "harness": &request.Harness, "base_commit": &request.BaseCommit,
		},
		map[string]any{
			"agent_state": &request.AgentState, "state_source": &request.StateSource, "summary": &request.StateSummary,
			"attach_session": &request.AttachSession, "rows": &request.Rows, "cols": &request.Cols,
		}); err != nil {
		return err
	}
	*r = request
	return nil
}

// AgentStatus returns the optional heartbeat metadata, or nil when absent.
func (r WorkflowStartRequest) AgentStatus() *WorkflowAgentStatus {
	if r.AgentState == "" && r.StateSource == "" && r.StateSummary == "" &&
		r.AttachSession == "" && r.Rows == 0 && r.Cols == 0 {
		return nil
	}
	return &WorkflowAgentStatus{
		AgentState: r.AgentState, StateSource: r.StateSource, Summary: r.StateSummary,
		AttachSession: r.AttachSession, Rows: r.Rows, Cols: r.Cols,
	}
}

// WithAgentStatus returns a copy carrying the supplied status metadata.
func (r WorkflowStartRequest) WithAgentStatus(s WorkflowAgentStatus) WorkflowStartRequest {
	r.AgentState, r.StateSource, r.StateSummary = s.AgentState, s.StateSource, s.Summary
	r.AttachSession, r.Rows, r.Cols = s.AttachSession, s.Rows, s.Cols
	return r
}

func (r WorkflowStartRequest) Validate() error {
	claim := WorkflowClaimRequest{RunID: r.RunID, Revision: r.Revision, Digest: r.Digest, Harness: r.Harness}
	if claim.Validate() != nil || r.Attempt < 1 || r.Attempt > math.MaxInt32 || !ValidGitCommit(r.BaseCommit) {
		return Invalid
	}
	if status := r.AgentStatus(); status != nil && status.Validate() != nil {
		return Invalid
	}
	return nil
}

type WorkflowStartReceipt struct {
	ProjectID    string `json:"project_id"`
	PlanRevision int    `json:"plan_revision"`
	PlanDigest   string `json:"plan_digest"`
	IssueID      string `json:"issue_id"`
	RunID        string `json:"run_id"`
	Attempt      int    `json:"attempt"`
	Harness      string `json:"harness"`
	BaseCommit   string `json:"base_commit"`
	Status       string `json:"status"`
}
