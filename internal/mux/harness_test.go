package mux

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinHarnessesValidateAndDiscover(t *testing.T) {
	reg := NewHarnessRegistry()
	profiles := reg.Profiles()
	if len(profiles) < 8 {
		t.Fatalf("expected at least 8 builtin harnesses, got %d", len(profiles))
	}
	for _, p := range profiles {
		if err := p.Validate(); err != nil {
			t.Fatalf("builtin harness %q failed validation: %v", p.ID, err)
		}
	}
	fakeLook := func(name string) (string, error) {
		switch name {
		case "codex":
			return "/usr/local/bin/codex", nil
		case "codebuddy":
			return "/usr/local/bin/codebuddy", nil
		default:
			return "", errors.New("not found")
		}
	}
	discovered := reg.Discover(fakeLook)
	if len(discovered) != len(profiles) {
		t.Fatalf("expected %d discovered entries, got %d", len(profiles), len(discovered))
	}
	rendered := FormatHarnessList(discovered)
	if !strings.Contains(rendered, "codex") || !strings.Contains(rendered, "installed") || !strings.Contains(rendered, "/usr/local/bin/codex") {
		t.Fatalf("expected installed codex in formatted list:\n%s", rendered)
	}
	if !strings.Contains(rendered, "claude") || !strings.Contains(rendered, "missing") {
		t.Fatalf("expected missing claude in formatted list:\n%s", rendered)
	}
}

func TestHarnessRegistryMergeAndResolve(t *testing.T) {
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "harnesses.json")
	cfgBody := `{
  "harnesses": [
    {
      "id": "codebuddy",
      "label": "CodeBuddy DeepSeek",
      "command": "codebuddy",
      "args": ["--sandbox"],
      "model_flag": "--model",
      "default_model": "deepseek-v4.1-flash",
      "prompt_mode": "pty_stdin",
      "env": {
        "CB_MODE": "fast"
      }
    },
    {
      "id": "mycli",
      "label": "My Custom CLI",
      "command": "my-agent-bin",
      "args": ["chat", "--quiet"],
      "prompt_mode": "flag",
      "prompt_flag": "-p"
    }
  ]
}`
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadHarnessRegistry(cfgPath)
	if err != nil {
		t.Fatalf("LoadHarnessRegistry failed: %v", err)
	}
	fakeLook := func(name string) (string, error) {
		if name == "codebuddy" {
			return "/opt/bin/codebuddy", nil
		}
		if name == "my-agent-bin" {
			return "/opt/bin/my-agent-bin", nil
		}
		return "", errors.New("not found")
	}

	// 1. Resolve overridden builtin harness: injects default_model + args + env.
	label, argv, env, err := reg.Resolve("codebuddy", fakeLook)
	if err != nil {
		t.Fatalf("resolve codebuddy: %v", err)
	}
	wantArgv := []string{"/opt/bin/codebuddy", "--sandbox", "--model", "deepseek-v4.1-flash"}
	if label != "CodeBuddy DeepSeek" || strings.Join(argv, "|") != strings.Join(wantArgv, "|") {
		t.Fatalf("unexpected resolved codebuddy: label=%q argv=%v", label, argv)
	}
	if len(env) != 1 || env[0] != "CB_MODE=fast" {
		t.Fatalf("unexpected resolved env: %v", env)
	}

	// 2. Explicit --model flag suppresses default_model injection.
	_, argv, _, err = reg.Resolve("codebuddy --model custom-m", fakeLook)
	if err != nil {
		t.Fatalf("resolve codebuddy with explicit model: %v", err)
	}
	wantExplicit := []string{"/opt/bin/codebuddy", "--sandbox", "--model", "custom-m"}
	if strings.Join(argv, "|") != strings.Join(wantExplicit, "|") {
		t.Fatalf("expected explicit model to override default_model, got %v", argv)
	}

	// 3. Resolve custom harness ID.
	label, argv, _, err = reg.Resolve("mycli --extra", fakeLook)
	if err != nil {
		t.Fatalf("resolve mycli: %v", err)
	}
	wantCustom := []string{"/opt/bin/my-agent-bin", "chat", "--quiet", "--extra"}
	if label != "My Custom CLI" || strings.Join(argv, "|") != strings.Join(wantCustom, "|") {
		t.Fatalf("unexpected resolved mycli: label=%q argv=%v", label, argv)
	}

	// 4. Raw command line not in registry falls back cleanly.
	label, argv, env, err = reg.Resolve("/bin/sh -c 'echo hi'", fakeLook)
	if err != nil {
		t.Fatalf("resolve raw command: %v", err)
	}
	wantRaw := []string{"/bin/sh", "-c", "echo hi"}
	if label != "sh" || strings.Join(argv, "|") != strings.Join(wantRaw, "|") || len(env) != 0 {
		t.Fatalf("unexpected raw command resolve: label=%q argv=%v env=%v", label, argv, env)
	}
}

func TestHarnessRegistryRejectsInvalidConfigs(t *testing.T) {
	// Missing explicit file must fail.
	if _, err := LoadHarnessRegistry(filepath.Join(t.TempDir(), "does-not-exist.json")); err == nil {
		t.Fatal("expected error for missing explicit harness config")
	}
	// Directory instead of regular file must fail.
	if _, err := LoadHarnessRegistry(t.TempDir()); err == nil {
		t.Fatal("expected error when harness config path is a directory")
	}

	badPayloads := []struct {
		name string
		body string
	}{
		{"empty_list", `{"harnesses":[]}`},
		{"unknown_field", `{"harnesses":[{"id":"x","command":"x","unknown":1}]}`},
		{"trailing_garbage", `{"harnesses":[{"id":"x","command":"x"}]}{}`},
		{"bad_id", `{"harnesses":[{"id":"Bad ID","command":"x"}]}`},
		{"empty_command", `{"harnesses":[{"id":"x","command":"   "}]}`},
		{"default_model_without_flag", `{"harnesses":[{"id":"x","command":"x","default_model":"m1"}]}`},
		{"flag_prompt_without_flag", `{"harnesses":[{"id":"x","command":"x","prompt_mode":"flag"}]}`},
		{"bad_prompt_mode", `{"harnesses":[{"id":"x","command":"x","prompt_mode":"magic"}]}`},
		{"reserved_bean_env_upper", `{"harnesses":[{"id":"x","command":"x","env":{"BEAN_MUX_SOCKET":"/tmp/evil"}}]}`},
		{"reserved_bean_env_lower", `{"harnesses":[{"id":"x","command":"x","env":{"bean_task_id":"fake"}}]}`},
		{"invalid_env_key", `{"harnesses":[{"id":"x","command":"x","env":{"1BAD":"v"}}]}`},
	}
	for _, tc := range badPayloads {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewHarnessRegistry()
			if err := reg.MergeJSON([]byte(tc.body)); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}

	// Control characters or empty spec in Resolve must be rejected.
	reg := NewHarnessRegistry()
	if _, _, _, err := reg.Resolve("   ", nil); err == nil {
		t.Fatal("expected empty command to be rejected")
	}
	if _, _, _, err := reg.Resolve("codex\x00evil", nil); err == nil {
		t.Fatal("expected control character in command to be rejected")
	}
}

func TestHarnessSystemPromptFlagInjection(t *testing.T) {
	reg := NewHarnessRegistry()
	claude, ok := reg.Lookup("claude")
	if !ok || !claude.SupportsSystemPrompt() || claude.SystemPromptFlag != "--append-system-prompt" {
		t.Fatalf("claude profile missing system prompt flag: %+v", claude)
	}
	if err := (HarnessProfile{ID: "bad", Command: "x", SystemPromptFlag: "--a b"}).Validate(); err == nil {
		t.Fatal("system_prompt_flag with spaces must be rejected")
	}
	fakeLook := func(name string) (string, error) {
		switch name {
		case "claude", "codex":
			return "/opt/bin/" + name, nil
		default:
			return "", errors.New("not found")
		}
	}
	label, argv, _, prof, injected, err := reg.ResolveWithSystemPrompt("claude --model m1", "BRAIN_MEMORY", fakeLook)
	if err != nil {
		t.Fatalf("ResolveWithSystemPrompt claude: %v", err)
	}
	if !injected || prof.ID != "claude" || label != claude.DisplayLabel() {
		t.Fatalf("expected claude injection: injected=%v prof=%+v label=%q", injected, prof, label)
	}
	want := []string{"/opt/bin/claude", "--model", "m1", "--append-system-prompt", "BRAIN_MEMORY"}
	if strings.Join(argv, "|") != strings.Join(want, "|") {
		t.Fatalf("claude argv = %v, want %v", argv, want)
	}
	_, argv, _, prof, injected, err = reg.ResolveWithSystemPrompt("codex", "BRAIN_MEMORY", fakeLook)
	if err != nil {
		t.Fatal(err)
	}
	if injected || prof.ID != "codex" || strings.Contains(strings.Join(argv, " "), "BRAIN_MEMORY") {
		t.Fatalf("unsupported profile must not be injected: injected=%v prof=%+v argv=%v", injected, prof, argv)
	}
	// WithSystemPrompt on an unsupported profile returns argv unchanged.
	got := prof.WithSystemPrompt([]string{"/opt/bin/codex"}, "BRAIN_MEMORY")
	if len(got) != 1 || got[0] != "/opt/bin/codex" {
		t.Fatalf("unsupported WithSystemPrompt changed argv: %v", got)
	}
}
