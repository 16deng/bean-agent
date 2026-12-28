package postgres

import (
	"errors"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func runtimeTestReport() domain.RuntimeReport {
	return domain.RuntimeReport{
		Driver:                   "claude",
		DisplayName:              "Local DeepSeek",
		ConfigJSON:               map[string]any{"profile": "work", "command": "claude"},
		CapabilitiesJSON:         map[string]any{"models": []any{"deepseek-chat"}, "resume": true},
		OrchestratorDisableLevel: "tool_filter",
	}
}

func findRuntime(runtimes []domain.Runtime, id string) (domain.Runtime, bool) {
	for _, runtime := range runtimes {
		if runtime.RuntimeID == id {
			return runtime, true
		}
	}
	return domain.Runtime{}, false
}

func TestRuntimeStoreLifecycleAndDeviceFencing(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	deviceA := pairWorkflowClaimDevice(t, s, "runtime-device-a")
	deviceB := pairWorkflowClaimDevice(t, s, "runtime-device-b")

	if _, err := s.PutRuntime(ctx, "not-a-valid-ticket", "rt-a", runtimeTestReport()); err != domain.InvalidDeviceTicket {
		t.Fatalf("invalid ticket err = %v", err)
	}
	if _, err := s.PutRuntime(ctx, deviceA.Ticket, "Bad ID", runtimeTestReport()); err != domain.Invalid {
		t.Fatalf("invalid runtime id err = %v", err)
	}
	badConfig := runtimeTestReport()
	badConfig.ConfigJSON = map[string]any{"api_key": "synthetic"}
	if _, err := s.PutRuntime(ctx, deviceA.Ticket, "rt-a", badConfig); err != domain.Invalid {
		t.Fatalf("sensitive config err = %v", err)
	}
	badBean := runtimeTestReport()
	badBean.ConfigJSON = map[string]any{"nested": map[string]any{"BEAN_OWNER_TOKEN": "synthetic"}}
	if _, err := s.PutRuntime(ctx, deviceA.Ticket, "rt-a", badBean); err != domain.Invalid {
		t.Fatalf("BEAN_* config err = %v", err)
	}
	badStatus := runtimeTestReport()
	badStatus.Status = domain.RuntimeStatusDisabled
	if _, err := s.PutRuntime(ctx, deviceA.Ticket, "rt-a", badStatus); err != domain.Invalid {
		t.Fatalf("worker disabled status err = %v", err)
	}

	created, err := s.PutRuntime(ctx, deviceA.Ticket, "rt-a", runtimeTestReport())
	if err != nil {
		t.Fatal(err)
	}
	if created.Device != deviceA.Device || created.Status != domain.RuntimeStatusOnline ||
		created.ConfigJSON["profile"] != "work" || created.CapabilitiesJSON["resume"] != true {
		t.Fatalf("created runtime = %+v", created)
	}

	hijack := runtimeTestReport()
	hijack.DisplayName = "Hijacked"
	if _, err := s.PutRuntime(ctx, deviceB.Ticket, "rt-a", hijack); err != domain.Denied {
		t.Fatalf("cross-device overwrite err = %v, want Denied", err)
	}
	list, err := s.ListRuntimes(ctx, "owner")
	if err != nil || len(list) != 1 || list[0].Device != deviceA.Device || list[0].DisplayName != "Local DeepSeek" {
		t.Fatalf("runtime after hijack attempt = %+v err=%v", list, err)
	}

	offline := runtimeTestReport()
	offline.Status = domain.RuntimeStatusOffline
	offline.DisplayName = "Local DeepSeek Offline"
	if got, err := s.PutRuntime(ctx, deviceA.Ticket, "rt-a", offline); err != nil ||
		got.Status != domain.RuntimeStatusOffline || got.DisplayName != "Local DeepSeek Offline" {
		t.Fatalf("offline report = %+v err=%v", got, err)
	}

	if got, err := s.SetRuntimeStatus(ctx, "owner", "rt-a", domain.RuntimeStatusDisabled); err != nil ||
		got.Status != domain.RuntimeStatusDisabled {
		t.Fatalf("disable runtime = %+v err=%v", got, err)
	}
	if _, err := s.SetRuntimeStatus(ctx, "main", "rt-a", domain.RuntimeStatusOnline); err != domain.Denied {
		t.Fatalf("main status change err = %v", err)
	}
	if _, err := s.SetRuntimeStatus(ctx, "owner", "rt-a", domain.RuntimeStatusOffline); err != domain.Invalid {
		t.Fatalf("owner setting offline err = %v", err)
	}

	disabledOnline := runtimeTestReport()
	disabledOnline.Status = domain.RuntimeStatusOnline
	disabledOnline.DisplayName = "Heartbeat While Disabled"
	if got, err := s.PutRuntime(ctx, deviceA.Ticket, "rt-a", disabledOnline); err != nil ||
		got.Status != domain.RuntimeStatusDisabled || got.DisplayName != "Heartbeat While Disabled" {
		t.Fatalf("disabled online heartbeat = %+v err=%v", got, err)
	}
	disabledOffline := runtimeTestReport()
	disabledOffline.Status = domain.RuntimeStatusOffline
	if got, err := s.PutRuntime(ctx, deviceA.Ticket, "rt-a", disabledOffline); err != nil ||
		got.Status != domain.RuntimeStatusDisabled {
		t.Fatalf("disabled offline heartbeat = %+v err=%v", got, err)
	}

	if got, err := s.SetRuntimeStatus(ctx, "owner", "rt-a", domain.RuntimeStatusOnline); err != nil ||
		got.Status != domain.RuntimeStatusOnline {
		t.Fatalf("enable runtime = %+v err=%v", got, err)
	}
	list, err = s.ListRuntimes(ctx, "main")
	if err != nil || len(list) != 1 || list[0].Status != domain.RuntimeStatusOnline {
		t.Fatalf("owner/main list online = %+v err=%v", list, err)
	}
	if _, err := s.ListRuntimes(ctx, "worker"); err != domain.Denied {
		t.Fatalf("worker list runtimes err = %v", err)
	}

	if _, err := s.SetRuntimeStatus(ctx, "owner", "rt-a", domain.RuntimeStatusDisabled); err != nil {
		t.Fatal(err)
	}
	list, err = s.ListRuntimes(ctx, "owner")
	if err != nil || len(list) != 1 || list[0].Status != domain.RuntimeStatusDisabled {
		t.Fatalf("fresh disabled projection = %+v err=%v", list, err)
	}
	if _, err := s.SetRuntimeStatus(ctx, "owner", "rt-a", domain.RuntimeStatusOnline); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Pool.Exec(ctx, `UPDATE bean_v2_runtimes
		SET last_seen_at=clock_timestamp()-interval '91 seconds' WHERE runtime_id='rt-a'`); err != nil {
		t.Fatal(err)
	}
	list, err = s.ListRuntimes(ctx, "owner")
	if err != nil || len(list) != 1 || list[0].Status != domain.RuntimeStatusOffline {
		t.Fatalf("stale runtime projection = %+v err=%v", list, err)
	}
	if got, err := s.PutRuntime(ctx, deviceA.Ticket, "rt-a", runtimeTestReport()); err != nil ||
		got.Status != domain.RuntimeStatusOnline {
		t.Fatalf("heartbeat refresh = %+v err=%v", got, err)
	}

	if err := s.RevokeDevice(ctx, "owner", deviceA.Device, deviceA.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutRuntime(ctx, deviceA.Ticket, "rt-a", runtimeTestReport()); err != domain.InvalidDeviceTicket {
		t.Fatalf("revoked device report err = %v", err)
	}
	list, err = s.ListRuntimes(ctx, "owner")
	if err != nil || len(list) != 1 || list[0].Status != domain.RuntimeStatusOffline {
		t.Fatalf("revoked device runtime projection = %+v err=%v", list, err)
	}
}

func expectedAgentConfigSHA(t *testing.T, s *Store, agentID string) string {
	t.Helper()
	agent, err := s.GetAgent(t.Context(), "owner", agentID)
	if err != nil {
		t.Fatal(err)
	}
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

func TestSkillStoreAndAgentCascade(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	device := pairWorkflowClaimDevice(t, s, "agent-runtime-device")
	runtime, err := s.PutRuntime(ctx, device.Ticket, "rt-main", runtimeTestReport())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetRuntimeStatus(ctx, "owner", runtime.RuntimeID, domain.RuntimeStatusOnline); err != nil {
		t.Fatal(err)
	}

	skillOneWrite := domain.SkillWrite{
		Name:        "Go Review",
		Description: "Go review checklist",
		SkillMD:     "# Review\n\nCheck errors and tests.\n",
		FilesJSON:   map[string]string{"references/checklist.md": "verify evidence"},
	}
	if _, err := s.PutSkill(ctx, "main", "skill-one", skillOneWrite); err != domain.Denied {
		t.Fatalf("main put skill err = %v", err)
	}
	if _, err := s.PutSkill(ctx, "worker", "skill-one", skillOneWrite); err != domain.Denied {
		t.Fatalf("worker put skill err = %v", err)
	}
	skillOne, err := s.PutSkill(ctx, "owner", "skill-one", skillOneWrite)
	if err != nil {
		t.Fatal(err)
	}
	if skillOne.Revision != 1 || skillOne.ContentSHA256 != domain.SkillContentSHA256(
		skillOneWrite.Name, skillOneWrite.Description, skillOneWrite.SkillMD, skillOneWrite.FilesJSON) {
		t.Fatalf("skill-one created = %+v", skillOne)
	}
	if _, err := s.PutSkill(ctx, "owner", "Bad ID", skillOneWrite); err != domain.Invalid {
		t.Fatalf("invalid skill id err = %v", err)
	}
	badPath := skillOneWrite
	badPath.FilesJSON = map[string]string{"../escape.md": "x"}
	if _, err := s.PutSkill(ctx, "owner", "skill-bad", badPath); err != domain.Invalid {
		t.Fatalf("path traversal err = %v", err)
	}
	badNUL := skillOneWrite
	badNUL.FilesJSON = map[string]string{"ref.md": "a\u0000b"}
	if _, err := s.PutSkill(ctx, "owner", "skill-bad", badNUL); err != domain.Invalid {
		t.Fatalf("NUL attachment err = %v", err)
	}

	skillTwo, err := s.PutSkill(ctx, "owner", "skill-two", domain.SkillWrite{
		Name: "Style", Description: "Style rules", SkillMD: "# Style\n" + strings.Repeat("rule\n", 4000),
	})
	if err != nil {
		t.Fatal(err)
	}
	skillThree, err := s.PutSkill(ctx, "owner", "skill-three", domain.SkillWrite{Name: "Unbound", SkillMD: "# Unbound\n"})
	if err != nil {
		t.Fatal(err)
	}
	listSkills, err := s.ListSkills(ctx, "main")
	if err != nil || len(listSkills) != 3 || listSkills[0].SkillID != "skill-one" ||
		listSkills[1].SkillID != "skill-three" || listSkills[2].SkillID != "skill-two" {
		t.Fatalf("list skills count=%d first=%q err=%v", len(listSkills), listSkills[0].SkillID, err)
	}
	if _, err := s.ListSkills(ctx, "worker"); err != domain.Denied {
		t.Fatalf("worker list skills err = %v", err)
	}
	if _, err := s.GetSkill(ctx, "worker", "skill-one"); err != domain.Denied {
		t.Fatalf("worker get skill err = %v", err)
	}
	if _, err := s.GetSkill(ctx, "main", "skill-missing"); err != domain.Missing {
		t.Fatalf("missing skill err = %v", err)
	}
	if _, err := s.GetSkill(ctx, "main", "Bad ID"); err != domain.Invalid {
		t.Fatalf("invalid get skill err = %v", err)
	}

	putAgent := func(agentID string, write domain.AgentWrite) domain.Agent {
		t.Helper()
		agent, err := s.PutAgent(ctx, "owner", agentID, write)
		if err != nil {
			t.Fatalf("put agent %s: %v", agentID, err)
		}
		return agent
	}
	if _, err := s.PutAgent(ctx, "main", "agent-a", domain.AgentWrite{
		DisplayName: "A", RuntimeID: runtime.RuntimeID, Model: "model",
	}); err != domain.Denied {
		t.Fatalf("main put agent err = %v", err)
	}
	if _, err := s.PutAgent(ctx, "worker", "agent-a", domain.AgentWrite{
		DisplayName: "A", RuntimeID: runtime.RuntimeID, Model: "model",
	}); err != domain.Denied {
		t.Fatalf("worker put agent err = %v", err)
	}
	if _, err := s.PutAgent(ctx, "owner", "agent-bad", domain.AgentWrite{
		DisplayName: "Bad", RuntimeID: runtime.RuntimeID, Model: "model",
		ReadOnly: true, AllowDispatchSubissues: true,
	}); err != domain.Invalid {
		t.Fatalf("read_only dispatch err = %v", err)
	}
	if _, err := s.PutAgent(ctx, "owner", "agent-bad", domain.AgentWrite{
		DisplayName: "Bad", RuntimeID: "rt-missing", Model: "model",
	}); err != domain.Missing {
		t.Fatalf("missing runtime err = %v", err)
	}
	if _, err := s.PutAgent(ctx, "owner", "agent-bad", domain.AgentWrite{
		DisplayName: "Bad", RuntimeID: runtime.RuntimeID, Model: "model", Skills: []string{"skill-missing"},
	}); err != domain.Missing {
		t.Fatalf("missing skill err = %v", err)
	}
	if _, err := s.PutAgent(ctx, "owner", "agent-bad", domain.AgentWrite{
		DisplayName: "Bad", RuntimeID: runtime.RuntimeID, Model: "model", ProjectID: "proj_missing",
	}); err != domain.Missing {
		t.Fatalf("missing project err = %v", err)
	}
	if _, err := s.PutAgent(ctx, "owner", "agent-bad", domain.AgentWrite{
		DisplayName: "Bad", RuntimeID: runtime.RuntimeID, Model: "model",
		Skills: []string{"skill-one", "skill-one"},
	}); err != domain.Invalid {
		t.Fatalf("duplicate skill err = %v", err)
	}

	agentA := putAgent("agent-a", domain.AgentWrite{
		DisplayName: "Agent A", RuntimeID: runtime.RuntimeID, Model: "deepseek-reasoner",
		ReasoningEffort: "high", SystemPrompt: "Review everything.",
		Skills: []string{"skill-two", "skill-one"},
	})
	if !agentA.DisableNativeOrchestrator || !agentA.Enabled || agentA.RuntimeStatus != domain.RuntimeStatusOnline ||
		len(agentA.Skills) != 2 || agentA.Skills[0].SkillID != "skill-two" || agentA.Skills[1].SkillID != "skill-one" ||
		agentA.Skills[0].Position != 0 || agentA.Skills[1].ContentSHA256 != skillOne.ContentSHA256 {
		t.Fatalf("agent-a created = %+v", agentA)
	}
	if agentA.ConfigSHA256 != expectedAgentConfigSHA(t, s, "agent-a") {
		t.Fatalf("agent-a config_sha256 = %q, expected recomputed value", agentA.ConfigSHA256)
	}
	agentB := putAgent("agent-b", domain.AgentWrite{
		DisplayName: "Agent B", RuntimeID: runtime.RuntimeID, Model: "model-b", Skills: []string{"skill-one"},
	})
	if agentB.ConfigSHA256 != expectedAgentConfigSHA(t, s, "agent-b") {
		t.Fatalf("agent-b config_sha256 mismatch")
	}

	// Updating a bound Skill refreshes every bound Agent in lock order.
	updatedWrite := skillOneWrite
	updatedWrite.SkillMD += "\nNew requirement.\n"
	updated, err := s.PutSkill(ctx, "owner", "skill-one", updatedWrite)
	if err != nil || updated.Revision != 2 || updated.ContentSHA256 == skillOne.ContentSHA256 {
		t.Fatalf("updated skill = %+v err=%v", updated, err)
	}
	refreshedA, err := s.GetAgent(ctx, "owner", "agent-a")
	if err != nil || refreshedA.ConfigSHA256 == agentA.ConfigSHA256 ||
		refreshedA.ConfigSHA256 != expectedAgentConfigSHA(t, s, "agent-a") ||
		refreshedA.Skills[1].ContentSHA256 != updated.ContentSHA256 || refreshedA.Skills[1].Revision != 2 {
		t.Fatalf("cascaded agent-a = %+v err=%v", refreshedA, err)
	}
	refreshedB, err := s.GetAgent(ctx, "owner", "agent-b")
	if err != nil || refreshedB.ConfigSHA256 == agentB.ConfigSHA256 ||
		refreshedB.ConfigSHA256 != expectedAgentConfigSHA(t, s, "agent-b") {
		t.Fatalf("cascaded agent-b = %+v err=%v", refreshedB, err)
	}

	// Updating an unbound Skill leaves bound Agents unchanged.
	unboundBefore := refreshedA.ConfigSHA256
	if _, err := s.PutSkill(ctx, "owner", "skill-three", domain.SkillWrite{Name: "Unbound v2", SkillMD: "# Unbound v2\n"}); err != nil {
		t.Fatal(err)
	}
	afterUnbound, err := s.GetAgent(ctx, "owner", "agent-a")
	if err != nil || afterUnbound.ConfigSHA256 != unboundBefore {
		t.Fatalf("unbound skill changed agent fingerprint: %+v err=%v", afterUnbound, err)
	}

	// Reordering mounts changes config_sha256 and preserves exact order.
	reordered := putAgent("agent-a", domain.AgentWrite{
		DisplayName: "Agent A", RuntimeID: runtime.RuntimeID, Model: "deepseek-reasoner",
		ReasoningEffort: "high", SystemPrompt: "Review everything.",
		Skills: []string{"skill-one", "skill-two"},
	})
	if reordered.ConfigSHA256 == refreshedA.ConfigSHA256 ||
		reordered.Skills[0].SkillID != "skill-one" || reordered.Skills[1].SkillID != "skill-two" ||
		reordered.ConfigSHA256 != expectedAgentConfigSHA(t, s, "agent-a") {
		t.Fatalf("reordered agent-a = %+v", reordered)
	}

	// Flag changes refresh the fingerprint as well.
	flagsChanged := putAgent("agent-a", domain.AgentWrite{
		DisplayName: "Agent A", RuntimeID: runtime.RuntimeID, Model: "deepseek-reasoner",
		ReasoningEffort: "high", SystemPrompt: "Review everything.", ReadOnly: true,
		SessionPolicy: "fresh_per_run", Enabled: domain.Bool(false),
		Skills: []string{"skill-one", "skill-two"},
	})
	if flagsChanged.ConfigSHA256 == reordered.ConfigSHA256 || flagsChanged.Enabled ||
		!flagsChanged.ReadOnly || flagsChanged.SessionPolicy != "fresh_per_run" ||
		flagsChanged.ConfigSHA256 != expectedAgentConfigSHA(t, s, "agent-a") {
		t.Fatalf("flag-updated agent-a = %+v", flagsChanged)
	}
	// Restore enabled agent for listing/deletion checks.
	putAgent("agent-a", domain.AgentWrite{
		DisplayName: "Agent A", RuntimeID: runtime.RuntimeID, Model: "deepseek-reasoner",
		ReasoningEffort: "high", SystemPrompt: "Review everything.",
		Skills: []string{"skill-two", "skill-one"},
	})

	listAgents, err := s.ListAgents(ctx, "main")
	if err != nil || len(listAgents) != 2 || listAgents[0].AgentID != "agent-a" || listAgents[1].AgentID != "agent-b" ||
		len(listAgents[0].Skills) != 2 || len(listAgents[1].Skills) != 1 {
		t.Fatalf("list agents = %+v err=%v", listAgents, err)
	}
	if _, err := s.ListAgents(ctx, "worker"); err != domain.Denied {
		t.Fatalf("worker list agents err = %v", err)
	}
	if _, err := s.GetAgent(ctx, "owner", "agent-missing"); err != domain.Missing {
		t.Fatalf("missing agent err = %v", err)
	}
	if _, err := s.GetAgent(ctx, "main", "Bad ID"); err != domain.Invalid {
		t.Fatalf("invalid agent id err = %v", err)
	}

	if _, err := s.SetRuntimeStatus(ctx, "owner", runtime.RuntimeID, domain.RuntimeStatusDisabled); err != nil {
		t.Fatal(err)
	}
	disabledView, err := s.GetAgent(ctx, "owner", "agent-a")
	if err != nil || disabledView.RuntimeStatus != domain.RuntimeStatusDisabled {
		t.Fatalf("agent runtime projection = %+v err=%v", disabledView, err)
	}
	if _, err := s.SetRuntimeStatus(ctx, "owner", runtime.RuntimeID, domain.RuntimeStatusOnline); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteSkill(ctx, "owner", "skill-one"); err != domain.InUse {
		t.Fatalf("delete referenced skill-one err = %v", err)
	}
	if err := s.DeleteSkill(ctx, "main", "skill-one"); err != domain.Denied {
		t.Fatalf("main delete skill err = %v", err)
	}
	if err := s.DeleteSkill(ctx, "owner", "skill-three"); err != nil {
		t.Fatalf("delete unbound skill err = %v", err)
	}
	if _, err := s.GetSkill(ctx, "main", "skill-three"); err != domain.Missing {
		t.Fatalf("deleted skill read err = %v", err)
	}
	if err := s.DeleteSkill(ctx, "owner", "skill-three"); err != domain.Missing {
		t.Fatalf("delete missing skill err = %v", err)
	}
	_ = skillTwo
	_ = skillThree
}

func TestAgentStoreReferencesAndDeletion(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	device := pairWorkflowClaimDevice(t, s, "agent-delete-device")
	runtime, err := s.PutRuntime(ctx, device.Ticket, "rt-delete", runtimeTestReport())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutSkill(ctx, "owner", "skill-ref", domain.SkillWrite{Name: "Ref", SkillMD: "# Ref\n"}); err != nil {
		t.Fatal(err)
	}
	agent, err := s.PutAgent(ctx, "owner", "agent-ref", domain.AgentWrite{
		DisplayName: "Agent Ref", RuntimeID: runtime.RuntimeID, Model: "model", Skills: []string{"skill-ref"},
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture())
	approveWorkflowPlanFixture(t, s, plan)
	var issueID string
	if err := s.Pool.QueryRow(ctx, `SELECT issue_id FROM bean_v2_issues WHERE project_id=$1 AND issue_key='z-root'`,
		workflowProject).Scan(&issueID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, `UPDATE bean_v2_issues SET assigned_agent_id=$1 WHERE issue_id=$2`, agent.AgentID, issueID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAgent(ctx, "owner", agent.AgentID); err != domain.InUse {
		t.Fatalf("delete issue-referenced agent err = %v", err)
	}
	if _, err := s.Pool.Exec(ctx, `UPDATE bean_v2_issues SET assigned_agent_id=NULL WHERE issue_id=$1`, issueID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, `UPDATE bean_v2_issues SET reviewer_agent_id=$1 WHERE issue_id=$2`, agent.AgentID, issueID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAgent(ctx, "owner", agent.AgentID); err != domain.InUse {
		t.Fatalf("delete reviewer-referenced agent err = %v", err)
	}
	if _, err := s.Pool.Exec(ctx, `UPDATE bean_v2_issues SET reviewer_agent_id=NULL WHERE issue_id=$1`, issueID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, `INSERT INTO bean_v2_runs
		(run_id, issue_id, attempt, kind, idempotency_key, request_payload_sha256, target_agent_id, status)
		VALUES ('run-agent-ref', $1, 1, 'execute', 'agent-ref-key', repeat('a', 64), $2, 'queued')`,
		issueID, agent.AgentID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAgent(ctx, "owner", agent.AgentID); err != domain.InUse {
		t.Fatalf("delete run-referenced agent err = %v", err)
	}
	if _, err := s.Pool.Exec(ctx, `DELETE FROM bean_v2_runs WHERE run_id='run-agent-ref'`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAgent(ctx, "main", agent.AgentID); err != domain.Denied {
		t.Fatalf("main delete agent err = %v", err)
	}
	if err := s.DeleteAgent(ctx, "owner", agent.AgentID); err != nil {
		t.Fatalf("delete unreferenced agent err = %v", err)
	}
	if _, err := s.GetAgent(ctx, "owner", agent.AgentID); !errors.Is(err, domain.Missing) {
		t.Fatalf("deleted agent read err = %v", err)
	}
	if err := s.DeleteAgent(ctx, "owner", agent.AgentID); err != domain.Missing {
		t.Fatalf("delete missing agent err = %v", err)
	}
	if err := s.DeleteSkill(ctx, "owner", "skill-ref"); err != nil {
		t.Fatalf("delete skill after agent cascade err = %v", err)
	}
}
