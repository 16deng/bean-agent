package domain

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const MaxWorkflowRunStatuses = 100

var workflowAttachSessionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// WorkflowAgentStatus is the bounded metadata reported on execute heartbeats.
// It never carries PTY bytes, tokens or memory bodies.
type WorkflowAgentStatus struct {
	AgentState    string `json:"agent_state"`
	StateSource   string `json:"state_source"`
	Summary       string `json:"summary,omitempty"`
	AttachSession string `json:"attach_session,omitempty"`
	Rows          int    `json:"rows,omitempty"`
	Cols          int    `json:"cols,omitempty"`
}

// Validate enforces the layered state/source enums and metadata bounds.
func (s WorkflowAgentStatus) Validate() error {
	switch s.AgentState {
	case "working", "blocked", "idle", "done", "unknown":
	default:
		return Invalid
	}
	switch s.StateSource {
	case "hook", "pty", "none":
	default:
		return Invalid
	}
	if !utf8.ValidString(s.Summary) || len(s.Summary) > 160 ||
		strings.ContainsFunc(s.Summary, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return Invalid
	}
	if s.Rows < 0 || s.Rows > 500 || s.Cols < 0 || s.Cols > 1000 || (s.Rows == 0) != (s.Cols == 0) {
		return Invalid
	}
	if s.AttachSession != "" &&
		(!workflowAttachSessionPattern.MatchString(s.AttachSession) || strings.Contains(s.AttachSession, "..")) {
		return Invalid
	}
	return nil
}

// WorkflowAttachSession derives the stable, bounded local attach session name
// for one execute attempt. It contains no credentials or host paths.
func WorkflowAttachSession(runID string, attempt int) string {
	digest := Hash([]byte(runID + "\x00" + strconv.Itoa(attempt)))
	return "pty_" + digest[:24]
}

// WorkflowRunStatusView is the owner-visible snapshot returned by the session
// status listing endpoint.
type WorkflowRunStatusView struct {
	ProjectID     string    `json:"project_id"`
	RunID         string    `json:"run_id"`
	Attempt       int       `json:"attempt"`
	AgentState    string    `json:"agent_state"`
	StateSource   string    `json:"state_source"`
	Summary       string    `json:"summary"`
	AttachSession string    `json:"attach_session"`
	Device        string    `json:"device"`
	Rows          int       `json:"rows"`
	Cols          int       `json:"cols"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Validate checks one status view against a project and metadata limits.
func (v WorkflowRunStatusView) Validate(projectID string) error {
	if !ValidProjectID(projectID) || v.ProjectID != projectID || !validWorkflowClaimID(v.RunID, "run_") ||
		v.Attempt < 1 || v.UpdatedAt.IsZero() {
		return Invalid
	}
	if v.Device != "" && !ValidRequestKey(v.Device) {
		return Invalid
	}
	status := WorkflowAgentStatus{
		AgentState: v.AgentState, StateSource: v.StateSource, Summary: v.Summary,
		AttachSession: v.AttachSession, Rows: v.Rows, Cols: v.Cols,
	}
	return status.Validate()
}
