package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5/pgxpool"
)

func expectedHTTPAgentConfigSHA(t *testing.T, agent domain.Agent) string {
	t.Helper()
	fingerprints := make([]domain.AgentSkillFingerprint, len(agent.Skills))
	for i, skill := range agent.Skills {
		fingerprints[i] = domain.AgentSkillFingerprint{SkillID: skill.SkillID, ContentSHA256: skill.ContentSHA256}
	}
	return domain.AgentConfigSHA256(domain.AgentConfigInput{
		RuntimeID: agent.RuntimeID, Model: agent.Model, ReasoningEffort: agent.ReasoningEffort,
		SystemPrompt: agent.SystemPrompt, DisableNativeOrchestrator: agent.DisableNativeOrchestrator,
		AllowDispatchSubissues: agent.AllowDispatchSubissues, ReadOnly: agent.ReadOnly,
		SessionPolicy: agent.SessionPolicy, Skills: fingerprints,
	})
}

func findHTTPRuntime(t *testing.T, runtimes []domain.Runtime, id string) domain.Runtime {
	t.Helper()
	for _, runtime := range runtimes {
		if runtime.RuntimeID == id {
			return runtime
		}
	}
	t.Fatalf("runtime %q not found in %+v", id, runtimes)
	return domain.Runtime{}
}

func TestAgentRuntimeSkillsHTTP(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	workerToken := strings.Repeat("w", 40)
	f.stop()
	f.start("BEAN_WORKER_TOKEN=" + workerToken)

	origin := "http://" + f.addr
	owner := client.Client{Addr: f.addr, Token: f.owner}
	mainClient := client.Client{Addr: f.addr, Token: f.main}
	workerBearer := client.Client{Addr: f.addr, Token: workerToken}
	rawClient := &http.Client{Transport: &http.Transport{Proxy: nil}}
	raw := func(method, path, auth string, body []byte) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, origin+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := rawClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	pairing, err := client.NewPairing(origin)
	if err != nil {
		t.Fatal(err)
	}
	pair := func(name string) (domain.DeviceSession, client.DeviceClient) {
		t.Helper()
		code, err := owner.PairDevice(ctx, name, 300)
		if err != nil {
			t.Fatal(err)
		}
		session, err := pairing.Redeem(ctx, code)
		if err != nil {
			t.Fatal(err)
		}
		device, err := client.NewDeviceClient(origin, session.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		return session, device
	}
	sessionA, deviceA := pair("rt-device-a")
	_, deviceB := pair("rt-device-b")

	report := domain.RuntimeReport{
		Driver:                   "claude",
		DisplayName:              "DeepSeek Dev",
		ConfigJSON:               map[string]any{"profile": "work", "command": "claude"},
		CapabilitiesJSON:         map[string]any{"models": []any{"deepseek-chat"}, "resume": true},
		OrchestratorDisableLevel: "tool_filter",
	}
	reportJSON, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if status := raw(http.MethodPut, "/v2/runtimes/rt-a", "Bearer "+workerToken, reportJSON); status != http.StatusForbidden {
		t.Fatalf("shared worker Bearer runtime report HTTP %d, want 403", status)
	}
	if status := raw(http.MethodPut, "/v2/runtimes/rt-a", "Bearer "+f.owner, reportJSON); status != http.StatusForbidden {
		t.Fatalf("owner Bearer runtime report HTTP %d, want 403", status)
	}
	if status := raw(http.MethodPut, "/v2/runtimes/rt-a", "Bearer invalid", reportJSON); status != http.StatusUnauthorized {
		t.Fatalf("invalid Bearer runtime report HTTP %d, want 401", status)
	}
	if status := raw(http.MethodPut, "/v2/runtimes/rt-a", "Device "+sessionA.Ticket, reportJSON); status != http.StatusOK {
		t.Fatalf("Device runtime report HTTP %d, want 200", status)
	}
	for name, body := range map[string]string{
		"sensitive key":     `{"driver":"claude","display_name":"Bad","config_json":{"api_key":"synthetic"},"orchestrator_disable_level":"hard"}`,
		"nested BEAN_* key": `{"driver":"claude","display_name":"Bad","config_json":{"nested":{"BEAN_OWNER_TOKEN":"synthetic"}},"orchestrator_disable_level":"hard"}`,
		"disabled status":   `{"driver":"claude","display_name":"Bad","orchestrator_disable_level":"hard","status":"disabled"}`,
	} {
		if status := raw(http.MethodPut, "/v2/runtimes/rt-bad", "Device "+sessionA.Ticket, []byte(body)); status != http.StatusBadRequest {
			t.Fatalf("%s runtime report HTTP %d, want 400", name, status)
		}
	}
	// The raw PUT above registered rt-a; use the DeviceClient for the rest.
	runtime, err := deviceA.ReportRuntime(ctx, "rt-a", report)
	if err != nil || runtime.Device != sessionA.Device || runtime.Status != domain.RuntimeStatusOnline ||
		runtime.ConfigJSON["profile"] != "work" || runtime.CapabilitiesJSON["resume"] != true {
		t.Fatalf("runtime report = %+v err=%v", runtime, err)
	}
	badConfig := report
	badConfig.ConfigJSON = map[string]any{"api_key": "synthetic-secret"}
	if _, err := deviceA.ReportRuntime(ctx, "rt-a", badConfig); !errors.Is(err, domain.Invalid) {
		t.Fatalf("sensitive config err = %v", err)
	}
	badNested := report
	badNested.ConfigJSON = map[string]any{"nested": map[string]any{"BEAN_OWNER_TOKEN": "synthetic"}}
	if _, err := deviceA.ReportRuntime(ctx, "rt-a", badNested); !errors.Is(err, domain.Invalid) {
		t.Fatalf("nested BEAN_* config err = %v", err)
	}
	badStatus := report
	badStatus.Status = domain.RuntimeStatusDisabled
	if _, err := deviceA.ReportRuntime(ctx, "rt-a", badStatus); !errors.Is(err, domain.Invalid) {
		t.Fatalf("worker disabled status err = %v", err)
	}
	if _, err := deviceB.ReportRuntime(ctx, "rt-a", report); !errors.Is(err, domain.Denied) {
		t.Fatalf("cross-device runtime overwrite err = %v", err)
	}
	runtimes, err := mainClient.ListRuntimes(ctx)
	if err != nil || len(runtimes) != 1 || runtimes[0].Device != sessionA.Device || runtimes[0].DisplayName != "DeepSeek Dev" {
		t.Fatalf("runtime list after hijack attempt = %+v err=%v", runtimes, err)
	}
	if _, err := workerBearer.ListRuntimes(ctx); !errors.Is(err, domain.Denied) {
		t.Fatalf("worker Bearer list runtimes err = %v", err)
	}
	if _, err := mainClient.SetRuntimeStatus(ctx, "rt-a", domain.RuntimeStatusDisabled); !errors.Is(err, domain.Denied) {
		t.Fatalf("main disable runtime err = %v", err)
	}
	if _, err := owner.SetRuntimeStatus(ctx, "rt-missing", domain.RuntimeStatusOnline); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing runtime status err = %v", err)
	}
	if got, err := owner.SetRuntimeStatus(ctx, "rt-a", domain.RuntimeStatusDisabled); err != nil ||
		got.Status != domain.RuntimeStatusDisabled {
		t.Fatalf("owner disable runtime = %+v err=%v", got, err)
	}
	onlineHeartbeat := report
	onlineHeartbeat.DisplayName = "Heartbeat While Disabled"
	if got, err := deviceA.ReportRuntime(ctx, "rt-a", onlineHeartbeat); err != nil ||
		got.Status != domain.RuntimeStatusDisabled || got.DisplayName != "Heartbeat While Disabled" {
		t.Fatalf("disabled online heartbeat = %+v err=%v", got, err)
	}
	offlineHeartbeat := report
	offlineHeartbeat.Status = domain.RuntimeStatusOffline
	if got, err := deviceA.ReportRuntime(ctx, "rt-a", offlineHeartbeat); err != nil ||
		got.Status != domain.RuntimeStatusDisabled {
		t.Fatalf("disabled offline heartbeat = %+v err=%v", got, err)
	}
	if got, err := owner.SetRuntimeStatus(ctx, "rt-a", domain.RuntimeStatusOnline); err != nil ||
		got.Status != domain.RuntimeStatusOnline {
		t.Fatalf("owner enable runtime = %+v err=%v", got, err)
	}
	if got, err := deviceA.ReportRuntime(ctx, "rt-a", offlineHeartbeat); err != nil ||
		got.Status != domain.RuntimeStatusOffline {
		t.Fatalf("owner-enabled offline heartbeat = %+v err=%v", got, err)
	}
	if got, err := deviceA.ReportRuntime(ctx, "rt-a", report); err != nil ||
		got.Status != domain.RuntimeStatusOnline {
		t.Fatalf("reported online runtime = %+v err=%v", got, err)
	}
	if runtimes, err = owner.ListRuntimes(ctx); err != nil ||
		findHTTPRuntime(t, runtimes, "rt-a").Status != domain.RuntimeStatusOnline {
		t.Fatalf("list runtimes after online = %+v err=%v", runtimes, err)
	}

	skillWrite := domain.SkillWrite{
		Name:        "Go Review",
		Description: "Go review checklist",
		SkillMD:     "# Go Review\n\nCheck tests and errors.\n",
		FilesJSON:   map[string]string{"references/checklist.md": "verify evidence"},
	}
	if _, err := mainClient.PutSkill(ctx, "skill-review", skillWrite); !errors.Is(err, domain.Denied) {
		t.Fatalf("main create skill err = %v", err)
	}
	if err := mainClient.DeleteSkill(ctx, "skill-review"); !errors.Is(err, domain.Denied) {
		t.Fatalf("main delete skill err = %v", err)
	}
	if _, err := workerBearer.PutSkill(ctx, "skill-review", skillWrite); !errors.Is(err, domain.Denied) {
		t.Fatalf("worker Bearer create skill err = %v", err)
	}
	skillReview, err := owner.PutSkill(ctx, "skill-review", skillWrite)
	if err != nil || skillReview.Revision != 1 ||
		skillReview.ContentSHA256 != domain.SkillContentSHA256(skillWrite.Name, skillWrite.Description, skillWrite.SkillMD, skillWrite.FilesJSON) {
		t.Fatalf("create skill-review = %+v err=%v", skillReview, err)
	}
	skillLarge, err := owner.PutSkill(ctx, "skill-large", domain.SkillWrite{
		Name: "Large Skill", SkillMD: "# Large\n" + strings.Repeat("x", 20<<10),
	})
	if err != nil || len(skillLarge.SkillMD) <= 16<<10 {
		t.Fatalf("large skill creation = len=%d err=%v", len(skillLarge.SkillMD), err)
	}
	skillStyle, err := owner.PutSkill(ctx, "skill-style", domain.SkillWrite{
		Name: "Style", Description: "Style guide", SkillMD: "# Style\n",
	})
	if err != nil || !domain.ValidDigest(skillStyle.ContentSHA256) {
		t.Fatalf("create skill-style = %+v err=%v", skillStyle, err)
	}
	if got, err := mainClient.GetSkill(ctx, "skill-review"); err != nil || got.ContentSHA256 != skillReview.ContentSHA256 {
		t.Fatalf("main get skill = %+v err=%v", got, err)
	}
	if list, err := mainClient.ListSkills(ctx); err != nil || len(list) != 3 {
		t.Fatalf("main list skills = %+v err=%v", list, err)
	}
	if _, err := workerBearer.GetSkill(ctx, "skill-review"); !errors.Is(err, domain.Denied) {
		t.Fatalf("worker Bearer get skill err = %v", err)
	}
	if _, err := mainClient.ListSkills(ctx); err != nil {
		t.Fatalf("main list skills with worker token configured: %v", err)
	}
	hugeSkill := []byte(`{"name":"Huge","skill_md":"` + strings.Repeat("x", domain.MaxSkillInputBytes) + `"}`)
	if status := raw(http.MethodPut, "/v2/skills/skill-huge", "Bearer "+f.owner, hugeSkill); status != http.StatusBadRequest {
		t.Fatalf("oversize skill input HTTP %d, want 400", status)
	}
	traversalBody, _ := json.Marshal(map[string]any{
		"name": "Bad Path", "skill_md": "# Bad", "files_json": map[string]string{"../escape.md": "x"},
	})
	if status := raw(http.MethodPut, "/v2/skills/skill-bad", "Bearer "+f.owner, traversalBody); status != http.StatusBadRequest {
		t.Fatalf("traversal skill attachment HTTP %d, want 400", status)
	}
	nulPathBody, _ := json.Marshal(map[string]any{
		"name": "Bad Path", "skill_md": "# Bad", "files_json": map[string]string{"ref\x00.md": "x"},
	})
	if status := raw(http.MethodPut, "/v2/skills/skill-bad", "Bearer "+f.owner, nulPathBody); status != http.StatusBadRequest {
		t.Fatalf("NUL skill attachment path HTTP %d, want 400", status)
	}
	nulContentBody, _ := json.Marshal(map[string]any{
		"name": "Bad Content", "skill_md": "# Bad", "files_json": map[string]string{"ref.md": "x\x00y"},
	})
	if status := raw(http.MethodPut, "/v2/skills/skill-bad", "Bearer "+f.owner, nulContentBody); status != http.StatusBadRequest {
		t.Fatalf("NUL skill attachment content HTTP %d, want 400", status)
	}

	agentWrite := domain.AgentWrite{
		DisplayName: "Dev Agent", RuntimeID: "rt-a", Model: "deepseek-reasoner",
		ReasoningEffort: "high", SystemPrompt: "Review everything.\n" + strings.Repeat("p", 20<<10),
		Skills: []string{"skill-style", "skill-review"},
	}
	if _, err := mainClient.PutAgent(ctx, "agent-dev", agentWrite); !errors.Is(err, domain.Denied) {
		t.Fatalf("main create agent err = %v", err)
	}
	if err := mainClient.DeleteAgent(ctx, "agent-dev"); !errors.Is(err, domain.Denied) {
		t.Fatalf("main delete agent err = %v", err)
	}
	if _, err := workerBearer.PutAgent(ctx, "agent-dev", agentWrite); !errors.Is(err, domain.Denied) {
		t.Fatalf("worker Bearer create agent err = %v", err)
	}
	agent, err := owner.PutAgent(ctx, "agent-dev", agentWrite)
	if err != nil || !agent.DisableNativeOrchestrator || !agent.Enabled || agent.ReadOnly ||
		agent.AllowDispatchSubissues || agent.SessionPolicy != "per_issue_warm" ||
		agent.RuntimeStatus != domain.RuntimeStatusOnline || len(agent.Skills) != 2 ||
		agent.Skills[0].SkillID != "skill-style" || agent.Skills[1].SkillID != "skill-review" ||
		agent.ConfigSHA256 != expectedHTTPAgentConfigSHA(t, agent) {
		t.Fatalf("create agent = %+v err=%v", agent, err)
	}
	agentDefaults, err := owner.PutAgent(ctx, "agent-default", domain.AgentWrite{
		DisplayName: "Default Agent", RuntimeID: "rt-a", Model: "model-default",
	})
	if err != nil || !agentDefaults.DisableNativeOrchestrator || !agentDefaults.Enabled ||
		agentDefaults.SessionPolicy != "per_issue_warm" || len(agentDefaults.Skills) != 0 ||
		agentDefaults.ConfigSHA256 != expectedHTTPAgentConfigSHA(t, agentDefaults) {
		t.Fatalf("default agent = %+v err=%v", agentDefaults, err)
	}
	if err := owner.DeleteAgent(ctx, "agent-default"); err != nil {
		t.Fatalf("delete default agent err = %v", err)
	}

	if status := raw(http.MethodPut, "/v2/agents/agent-huge", "Bearer "+f.owner,
		[]byte(`{"display_name":"Huge","runtime_id":"rt-a","model":"m","system_prompt":"`+
			strings.Repeat("x", domain.MaxAgentInputBytes)+`"}`)); status != http.StatusBadRequest {
		t.Fatalf("oversize agent input HTTP %d, want 400", status)
	}
	conflictFlags, _ := json.Marshal(map[string]any{
		"display_name": "Bad Flags", "runtime_id": "rt-a", "model": "m",
		"read_only": true, "allow_dispatch_subissues": true,
	})
	if status := raw(http.MethodPut, "/v2/agents/agent-bad", "Bearer "+f.owner, conflictFlags); status != http.StatusBadRequest {
		t.Fatalf("read_only+dispatch agent HTTP %d, want 400", status)
	}
	if _, err := owner.PutAgent(ctx, "agent-bad", domain.AgentWrite{
		DisplayName: "Missing Runtime", RuntimeID: "rt-missing", Model: "m",
	}); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing runtime agent err = %v", err)
	}

	reorderedWrite := agentWrite
	reorderedWrite.Skills = []string{"skill-review", "skill-style"}
	reordered, err := owner.PutAgent(ctx, "agent-dev", reorderedWrite)
	if err != nil || reordered.ConfigSHA256 == agent.ConfigSHA256 ||
		reordered.Skills[0].SkillID != "skill-review" || reordered.Skills[1].SkillID != "skill-style" ||
		reordered.ConfigSHA256 != expectedHTTPAgentConfigSHA(t, reordered) {
		t.Fatalf("reordered agent = %+v err=%v", reordered, err)
	}
	if err := owner.DeleteSkill(ctx, "skill-review"); !errors.Is(err, domain.InUse) {
		t.Fatalf("delete referenced skill err = %v", err)
	}
	updatedSkillWrite := skillWrite
	updatedSkillWrite.SkillMD += "\nCheck race tests.\n"
	updatedSkill, err := owner.PutSkill(ctx, "skill-review", updatedSkillWrite)
	if err != nil || updatedSkill.Revision != 2 || updatedSkill.ContentSHA256 == skillReview.ContentSHA256 {
		t.Fatalf("update skill-review = %+v err=%v", updatedSkill, err)
	}
	agentAfterSkill, err := owner.GetAgent(ctx, "agent-dev")
	if err != nil || agentAfterSkill.ConfigSHA256 == reordered.ConfigSHA256 ||
		agentAfterSkill.ConfigSHA256 != expectedHTTPAgentConfigSHA(t, agentAfterSkill) ||
		agentAfterSkill.Skills[0].ContentSHA256 != updatedSkill.ContentSHA256 ||
		agentAfterSkill.Skills[0].Revision != 2 {
		t.Fatalf("agent after skill update = %+v err=%v", agentAfterSkill, err)
	}
	if _, err := owner.PutSkill(ctx, "skill-large", domain.SkillWrite{
		Name: "Large Skill v2", SkillMD: "# Large v2\n" + strings.Repeat("y", 20<<10),
	}); err != nil {
		t.Fatal(err)
	}
	agentAfterUnbound, err := owner.GetAgent(ctx, "agent-dev")
	if err != nil || agentAfterUnbound.ConfigSHA256 != agentAfterSkill.ConfigSHA256 {
		t.Fatalf("unbound skill changed agent config: %+v err=%v", agentAfterUnbound, err)
	}
	if list, err := mainClient.ListAgents(ctx); err != nil || len(list) != 1 || list[0].AgentID != "agent-dev" {
		t.Fatalf("main list agents = %+v err=%v", list, err)
	}
	if _, err := workerBearer.ListAgents(ctx); !errors.Is(err, domain.Denied) {
		t.Fatalf("worker Bearer list agents err = %v", err)
	}
	if _, err := owner.GetAgent(ctx, "agent-missing"); !errors.Is(err, domain.Missing) {
		t.Fatalf("missing agent err = %v", err)
	}

	const projectID = "agent-http-project"
	base := strings.Repeat("a", 40)
	if _, err := owner.RegisterProject(ctx, domain.ProjectRegistration{
		ProjectID: projectID, Name: projectID, InitialCommit: base,
	}); err != nil {
		t.Fatal(err)
	}
	plan, err := owner.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Check agent references", BaseCommit: base, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{{
			IssueKey: "task", Title: "Task", Role: "developer", WritePaths: []string{"README.md"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, plan.Revision, plan.Digest); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var issueID string
	if err := pool.QueryRow(ctx, `SELECT issue_id FROM bean_v2_issues WHERE project_id=$1 AND issue_key='task'`,
		projectID).Scan(&issueID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE bean_v2_issues SET assigned_agent_id=$1 WHERE issue_id=$2`,
		agentAfterSkill.AgentID, issueID); err != nil {
		t.Fatal(err)
	}
	if err := owner.DeleteAgent(ctx, "agent-dev"); !errors.Is(err, domain.InUse) {
		t.Fatalf("delete issue-referenced agent err = %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE bean_v2_issues SET assigned_agent_id=NULL WHERE issue_id=$1`, issueID); err != nil {
		t.Fatal(err)
	}
	if err := owner.DeleteAgent(ctx, "agent-dev"); err != nil {
		t.Fatalf("delete unreferenced agent err = %v", err)
	}
	if _, err := owner.GetAgent(ctx, "agent-dev"); !errors.Is(err, domain.Missing) {
		t.Fatalf("deleted agent read err = %v", err)
	}
	if err := owner.DeleteSkill(ctx, "skill-review"); err != nil {
		t.Fatalf("delete skill after agent removal err = %v", err)
	}
	if _, err := owner.GetSkill(ctx, "skill-review"); !errors.Is(err, domain.Missing) {
		t.Fatalf("deleted skill read err = %v", err)
	}
}
