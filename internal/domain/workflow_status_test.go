package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestWorkflowStartRequestOptionalAgentStatus(t *testing.T) {
	base := map[string]any{"revision": 2, "digest": strings.Repeat("a", 64), "harness": "codex", "base_commit": strings.Repeat("b", 40)}
	raw, _ := json.Marshal(base)
	var req WorkflowStartRequest
	if err := req.UnmarshalJSON(raw); err != nil || req.AgentStatus() != nil {
		t.Fatalf("legacy request without status: %+v err=%v", req, err)
	}
	base["agent_state"] = "blocked"
	base["state_source"] = "pty"
	base["summary"] = "Do you want to proceed?"
	base["attach_session"] = WorkflowAttachSession("run_"+strings.Repeat("c", 64), 1)
	base["rows"] = 24
	base["cols"] = 80
	raw, _ = json.Marshal(base)
	if err := req.UnmarshalJSON(raw); err != nil {
		t.Fatalf("status request decode: %v", err)
	}
	req.RunID, req.Attempt = "run_"+strings.Repeat("c", 64), 1
	st := req.AgentStatus()
	if st == nil || st.AgentState != "blocked" || st.StateSource != "pty" || st.Summary != "Do you want to proceed?" || st.Rows != 24 || st.Cols != 80 || st.AttachSession == "" {
		t.Fatalf("status decode = %+v", st)
	}
	if err := req.Validate(); err != nil {
		t.Fatalf("valid status request rejected: %v", err)
	}
	// Unknown fields and invalid enum/geometry values are rejected.
	extra := cloneMap(base)
	extra["unknown"] = true
	rawExtra, _ := json.Marshal(extra)
	if err := req.UnmarshalJSON(rawExtra); err == nil {
		t.Fatal("unknown top-level field accepted")
	}
	for name, mutate := range map[string]func(map[string]any){
		"bad state":  func(m map[string]any) { m["agent_state"] = "error" },
		"bad source": func(m map[string]any) { m["state_source"] = "none?" },
		"rows only":  func(m map[string]any) { m["cols"] = 0 },
		"bad attach": func(m map[string]any) { m["attach_session"] = "../escape" },
		"long sum":   func(m map[string]any) { m["summary"] = strings.Repeat("x", 161) },
	} {
		m := cloneMap(base)
		mutate(m)
		raw, _ = json.Marshal(m)
		reqBad := WorkflowStartRequest{}
		if err := reqBad.UnmarshalJSON(raw); err != nil {
			t.Fatalf("%s decode: %v", name, err)
		}
		reqBad.RunID, reqBad.Attempt = "run_"+strings.Repeat("c", 64), 1
		if err := reqBad.Validate(); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// WithAgentStatus round-trips the exact metadata.
	updated := req.WithAgentStatus(WorkflowAgentStatus{AgentState: "working", StateSource: "hook", Summary: "running", Rows: 24, Cols: 80, AttachSession: st.AttachSession})
	if got := updated.AgentStatus(); got == nil || got.AgentState != "working" || got.StateSource != "hook" {
		t.Fatalf("WithAgentStatus = %+v", got)
	}
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+2)
	for k, v := range m {
		out[k] = v
	}
	return out
}

func TestWorkflowRunStatusViewValidationAndAttachSession(t *testing.T) {
	project := "fixture-project"
	runID := "run_" + strings.Repeat("d", 64)
	session := WorkflowAttachSession(runID, 2)
	if session != WorkflowAttachSession(runID, 2) || !workflowAttachSessionPattern.MatchString(session) || strings.Contains(session, runID) {
		t.Fatalf("attach session = %q", session)
	}
	view := WorkflowRunStatusView{
		ProjectID: project, RunID: runID, Attempt: 1, AgentState: "blocked", StateSource: "pty",
		Summary: "Approve?", AttachSession: session, Rows: 24, Cols: 80, UpdatedAt: time.Now().UTC(),
	}
	if err := view.Validate(project); err != nil {
		t.Fatalf("valid view rejected: %v", err)
	}
	bad := view
	bad.ProjectID = "other"
	if bad.Validate(project) == nil {
		t.Fatal("wrong project accepted")
	}
	bad = view
	bad.Attempt = 0
	if bad.Validate(project) == nil {
		t.Fatal("zero attempt accepted")
	}
	bad = view
	bad.AgentState = "bogus"
	if bad.Validate(project) == nil {
		t.Fatal("bogus state accepted")
	}
}
