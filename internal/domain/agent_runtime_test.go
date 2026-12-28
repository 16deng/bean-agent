package domain

import (
	"strings"
	"testing"
	"time"
)

func TestAgentRuntimeIdentifiersAndRuntimeReport(t *testing.T) {
	for _, id := range []string{"a", "a1", "rt-one", "local-claude_ds", "a" + strings.Repeat("b", 63)} {
		if !ValidRuntimeID(id) || !ValidSkillID(id) || !ValidAgentID(id) {
			t.Fatalf("valid id rejected: %q", id)
		}
	}
	for _, id := range []string{"", "-a", "A", "a.b", "a/b", "a b", "a" + strings.Repeat("b", 64), "开发"} {
		if ValidRuntimeID(id) || ValidSkillID(id) || ValidAgentID(id) {
			t.Fatalf("invalid id accepted: %q", id)
		}
	}

	base := RuntimeReport{
		Driver:                   "claude",
		DisplayName:              "DeepSeek 开发机",
		OrchestratorDisableLevel: "tool_filter",
		ConfigJSON:               map[string]any{"profile": "work", "command": "claude", "max_tokens": 4096},
		CapabilitiesJSON:         map[string]any{"models": []any{"deepseek-chat"}, "resume": true},
	}
	normalized, err := base.Normalize()
	if err != nil || normalized.Status != RuntimeStatusOnline ||
		len(normalized.ConfigJSON) != 3 || len(normalized.CapabilitiesJSON) != 2 {
		t.Fatalf("normalize runtime report = %+v err=%v", normalized, err)
	}
	offline := base
	offline.Status = RuntimeStatusOffline
	if _, err := offline.Normalize(); err != nil {
		t.Fatalf("offline report rejected: %v", err)
	}
	disabled := base
	disabled.Status = RuntimeStatusDisabled
	if _, err := disabled.Normalize(); err != Invalid {
		t.Fatalf("disabled report status err = %v, want Invalid", err)
	}
	for _, mutate := range []func(*RuntimeReport){
		func(r *RuntimeReport) { r.Driver = "unknown" },
		func(r *RuntimeReport) { r.DisplayName = " " },
		func(r *RuntimeReport) { r.DisplayName = "bad\nname" },
		func(r *RuntimeReport) { r.DisplayName = strings.Repeat("x", 129) },
		func(r *RuntimeReport) { r.OrchestratorDisableLevel = "none" },
		func(r *RuntimeReport) { r.Status = "disabled" },
		func(r *RuntimeReport) { r.Status = "busy" },
		func(r *RuntimeReport) {
			r.ConfigJSON = map[string]any{"blob": strings.Repeat("x", MaxRuntimeJSONBytes)}
		},
		func(r *RuntimeReport) {
			r.CapabilitiesJSON = map[string]any{"blob": strings.Repeat("x", MaxRuntimeJSONBytes)}
		},
	} {
		bad := base
		mutate(&bad)
		if _, err := bad.Normalize(); err != Invalid {
			t.Fatalf("invalid runtime report accepted: %+v err=%v", bad, err)
		}
	}
	for _, config := range []map[string]any{
		{"api_key": "x"},
		{"API_KEY": "x"},
		{"apiKey": "x"},
		{"access_token": "x"},
		{"ANTHROPIC_AUTH_TOKEN": "x"},
		{"password": "x"},
		{"BEAN_OWNER_TOKEN": "x"},
		{"bean_device_ticket": "x"},
		{"nested": map[string]any{"client_secret": "x"}},
		{"env": map[string]any{"SAFE": "x"}},
		{"items": []any{map[string]any{"secret_key": "x"}}},
		{"bad\u0000key": "x"},
		{"text": "a\u0000b"},
	} {
		bad := base
		bad.ConfigJSON = config
		if _, err := bad.Normalize(); err != Invalid {
			t.Fatalf("sensitive/invalid config accepted: %#v err=%v", config, err)
		}
	}

	view := Runtime{RuntimeID: "rt-1", Device: "device-1", Driver: "claude", DisplayName: "Dev",
		ConfigJSON: map[string]any{"profile": "work"}, CapabilitiesJSON: map[string]any{},
		OrchestratorDisableLevel: "hard", Status: RuntimeStatusDisabled,
		LastSeenAt: time.Now(), CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := view.Validate(); err != nil {
		t.Fatalf("valid runtime view rejected: %v", err)
	}
	view.ConfigJSON = map[string]any{"token": "x"}
	if err := view.Validate(); err != Invalid {
		t.Fatalf("credential runtime view err = %v", err)
	}
}

func TestSkillWriteValidationAndDigest(t *testing.T) {
	write := SkillWrite{
		Name:        "go-review",
		Description: "Go 审查清单",
		SkillMD:     "# Review\n\nCheck errors.\n",
		FilesJSON: map[string]string{
			"references/checklist.md": "avoid ignored errors\n",
			"notes/a.txt":             "alpha",
		},
	}
	normalized, digest, err := write.Normalize()
	if err != nil || !ValidDigest(digest) || normalized.Name != "go-review" ||
		normalized.FilesJSON["references/checklist.md"] == "" {
		t.Fatalf("normalize skill = %+v digest=%q err=%v", normalized, digest, err)
	}
	if _, again, err := write.Normalize(); err != nil || again != digest {
		t.Fatalf("repeat digest = %q want %q err=%v", again, digest, err)
	}
	reordered := write
	reordered.FilesJSON = map[string]string{
		"notes/a.txt":             "alpha",
		"references/checklist.md": "avoid ignored errors\n",
	}
	if _, other, err := reordered.Normalize(); err != nil || other != digest {
		t.Fatalf("map order changed digest: %q vs %q (%v)", other, digest, err)
	}
	empty := write
	empty.FilesJSON = nil
	if norm, _, err := empty.Normalize(); err != nil || norm.FilesJSON == nil || len(norm.FilesJSON) != 0 {
		t.Fatalf("nil files not normalized to empty object: %+v err=%v", norm, err)
	}
	for name, mutate := range map[string]func(*SkillWrite){
		"missing name":     func(w *SkillWrite) { w.Name = " " },
		"long name":        func(w *SkillWrite) { w.Name = strings.Repeat("a", 129) },
		"name control":     func(w *SkillWrite) { w.Name = "a\nb" },
		"long description": func(w *SkillWrite) { w.Description = strings.Repeat("a", 501) },
		"empty skill md":   func(w *SkillWrite) { w.SkillMD = "" },
		"long skill md":    func(w *SkillWrite) { w.SkillMD = strings.Repeat("x", MaxSkillMDBytes+1) },
		"nul skill md":     func(w *SkillWrite) { w.SkillMD = "a\u0000b" },
		"traversal path":   func(w *SkillWrite) { w.FilesJSON = map[string]string{"../escape.md": "x"} },
		"embedded dotdot":  func(w *SkillWrite) { w.FilesJSON = map[string]string{"a/../b.md": "x"} },
		"absolute path":    func(w *SkillWrite) { w.FilesJSON = map[string]string{"/etc/passwd": "x"} },
		"windows path":     func(w *SkillWrite) { w.FilesJSON = map[string]string{"a\\b.md": "x"} },
		"drive path":       func(w *SkillWrite) { w.FilesJSON = map[string]string{"C:/b.md": "x"} },
		"nul path":         func(w *SkillWrite) { w.FilesJSON = map[string]string{"a\u0000b.md": "x"} },
		"dot path":         func(w *SkillWrite) { w.FilesJSON = map[string]string{"./a.md": "x"} },
		"empty segment":    func(w *SkillWrite) { w.FilesJSON = map[string]string{"a//b.md": "x"} },
		"nul content":      func(w *SkillWrite) { w.FilesJSON = map[string]string{"a.md": "x\u0000y"} },
		"oversize files": func(w *SkillWrite) {
			w.FilesJSON = map[string]string{"a.md": strings.Repeat("x", MaxSkillFilesJSONBytes)}
		},
	} {
		bad := write
		mutate(&bad)
		if _, _, err := bad.Normalize(); err != Invalid {
			t.Fatalf("%s accepted: %#v err=%v", name, bad, err)
		}
	}

	changed := write
	changed.SkillMD += "\nmore"
	if _, other, _ := changed.Normalize(); other == digest {
		t.Fatal("changed skill content kept the same content_sha256")
	}
	changed = write
	changed.FilesJSON = map[string]string{"references/checklist.md": "changed"}
	if _, other, _ := changed.Normalize(); other == digest {
		t.Fatal("changed attachment kept the same content_sha256")
	}

	view := Skill{SkillID: "go-review", Name: normalized.Name, Description: normalized.Description,
		SkillMD: normalized.SkillMD, FilesJSON: normalized.FilesJSON, ContentSHA256: digest,
		Revision: 1, CreatedBy: "owner", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := view.Validate(); err != nil {
		t.Fatalf("valid skill view rejected: %v", err)
	}
	view.SkillMD += "tampered"
	if err := view.Validate(); err != Invalid {
		t.Fatalf("tampered skill view err = %v", err)
	}
}

func TestAgentWriteNormalizationAndConfigFingerprint(t *testing.T) {
	write := AgentWrite{
		DisplayName:     "审查 Agent",
		RuntimeID:       "local-claude",
		Model:           "deepseek-reasoner",
		ReasoningEffort: "high",
		SystemPrompt:    "Review evidence.",
		Skills:          []string{"go-review", "security"},
	}
	normalized, err := write.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if normalized.Scope != "project" || normalized.SessionPolicy != "per_issue_warm" ||
		!normalized.DisableNativeOrchestrator || !normalized.Enabled ||
		normalized.AllowDispatchSubissues || normalized.ReadOnly ||
		len(normalized.Skills) != 2 || normalized.Skills[0] != "go-review" || normalized.Skills[1] != "security" {
		t.Fatalf("defaults not applied: %+v", normalized)
	}
	alias := write
	alias.Skills = nil
	alias.SkillIDs = []string{"go-review", "security"}
	if got, err := alias.Normalize(); err != nil || strings.Join(got.Skills, ",") != "go-review,security" {
		t.Fatalf("skill_ids alias = %+v err=%v", got, err)
	}
	both := write
	both.SkillIDs = []string{"security"}
	if _, err := both.Normalize(); err != Invalid {
		t.Fatalf("both skills and skill_ids err = %v", err)
	}
	disabled := write
	disabled.DisableNativeOrchestrator = Bool(false)
	disabled.Enabled = Bool(false)
	disabled.ReadOnly = true
	if got, err := disabled.Normalize(); err != nil || got.DisableNativeOrchestrator || got.Enabled || !got.ReadOnly {
		t.Fatalf("explicit flags = %+v err=%v", got, err)
	}

	for name, mutate := range map[string]func(*AgentWrite){
		"blank display":       func(w *AgentWrite) { w.DisplayName = " " },
		"long display":        func(w *AgentWrite) { w.DisplayName = strings.Repeat("x", 129) },
		"display control":     func(w *AgentWrite) { w.DisplayName = "a\tb" },
		"bad runtime id":      func(w *AgentWrite) { w.RuntimeID = "Bad ID" },
		"blank model":         func(w *AgentWrite) { w.Model = "" },
		"long model":          func(w *AgentWrite) { w.Model = strings.Repeat("x", 129) },
		"bad effort":          func(w *AgentWrite) { w.ReasoningEffort = "ultra" },
		"bad session policy":  func(w *AgentWrite) { w.SessionPolicy = "forever" },
		"bad scope":           func(w *AgentWrite) { w.Scope = "team" },
		"global with project": func(w *AgentWrite) { w.Scope = "global"; w.ProjectID = "proj_left" },
		"bad project id":      func(w *AgentWrite) { w.ProjectID = "Bad Project" },
		"long prompt":         func(w *AgentWrite) { w.SystemPrompt = strings.Repeat("x", MaxAgentSystemPromptBytes+1) },
		"nul prompt":          func(w *AgentWrite) { w.SystemPrompt = "a\u0000b" },
		"read only dispatch":  func(w *AgentWrite) { w.ReadOnly = true; w.AllowDispatchSubissues = true },
		"duplicate skill":     func(w *AgentWrite) { w.Skills = []string{"go-review", "go-review"} },
		"invalid skill id":    func(w *AgentWrite) { w.Skills = []string{"Bad Skill"} },
		"too many skills":     func(w *AgentWrite) { w.Skills = make([]string, 65) },
	} {
		bad := write
		mutate(&bad)
		if _, err := bad.Normalize(); err != Invalid {
			t.Fatalf("%s accepted: %+v err=%v", name, bad, err)
		}
	}

	input := AgentConfigInput{
		RuntimeID: "local-claude", Model: "deepseek-reasoner", ReasoningEffort: "high",
		SystemPrompt: "Review evidence.", DisableNativeOrchestrator: true,
		SessionPolicy: "per_issue_warm",
		Skills: []AgentSkillFingerprint{
			{SkillID: "go-review", ContentSHA256: Hash([]byte("review"))},
			{SkillID: "security", ContentSHA256: Hash([]byte("security"))},
		},
	}
	base := AgentConfigSHA256(input)
	if !ValidDigest(base) {
		t.Fatalf("config sha = %q", base)
	}
	if again := AgentConfigSHA256(input); again != base {
		t.Fatalf("fingerprint not deterministic: %q vs %q", again, base)
	}
	for name, mutate := range map[string]func(*AgentConfigInput){
		"runtime":        func(i *AgentConfigInput) { i.RuntimeID = "other" },
		"model":          func(i *AgentConfigInput) { i.Model = "other" },
		"reasoning":      func(i *AgentConfigInput) { i.ReasoningEffort = "low" },
		"prompt":         func(i *AgentConfigInput) { i.SystemPrompt += "!" },
		"disable native": func(i *AgentConfigInput) { i.DisableNativeOrchestrator = false },
		"allow dispatch": func(i *AgentConfigInput) { i.AllowDispatchSubissues = true },
		"read only":      func(i *AgentConfigInput) { i.ReadOnly = true },
		"session policy": func(i *AgentConfigInput) { i.SessionPolicy = "fresh_per_run" },
		"skill order":    func(i *AgentConfigInput) { i.Skills[0], i.Skills[1] = i.Skills[1], i.Skills[0] },
		"skill digest":   func(i *AgentConfigInput) { i.Skills[0].ContentSHA256 = Hash([]byte("changed")) },
		"skill identity": func(i *AgentConfigInput) { i.Skills[0].SkillID = "other" },
	} {
		changed := input
		changed.Skills = append([]AgentSkillFingerprint(nil), input.Skills...)
		mutate(&changed)
		if got := AgentConfigSHA256(changed); got == base {
			t.Fatalf("%s change did not change config_sha256", name)
		}
	}
	noSkills := input
	noSkills.Skills = nil
	emptySkills := input
	emptySkills.Skills = []AgentSkillFingerprint{}
	if AgentConfigSHA256(noSkills) != AgentConfigSHA256(emptySkills) {
		t.Fatal("nil and empty skills produced different fingerprints")
	}
}
