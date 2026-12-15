//go:build linux

package mux

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHarnessesSubcommandAndDiscovery(t *testing.T) {
	binDir := t.TempDir()
	script := filepath.Join(binDir, "demo-harness-cli")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho ok\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cfgPath := filepath.Join(t.TempDir(), "harnesses.json")
	cfg := `{
  "harnesses": [
    {
      "id": "demo",
      "label": "Demo Harness",
      "command": "demo-harness-cli",
      "args": ["--fast"],
      "model_flag": "--model",
      "default_model": "demo-v1",
      "env": {"DEMO_FLAG": "yes"}
    }
  ]
}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Command([]string{"harnesses", "--harnesses", cfgPath}, nil, &out, &out); err != nil {
		t.Fatalf("bean mux harnesses failed: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "demo") || !strings.Contains(got, "installed") || !strings.Contains(got, script) || !strings.Contains(got, "--model demo-v1") {
		t.Fatalf("unexpected harnesses output:\n%s", got)
	}

	// Verify DiscoverCLIsWithRegistry includes custom harness args/env and fallback shell.
	reg, err := LoadHarnessRegistry(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	clis := DiscoverCLIsWithRegistry(reg)
	foundDemo := false
	for _, c := range clis {
		if c.ID == "demo" {
			foundDemo = true
			if c.Path != script || strings.Join(c.Args, " ") != "--fast --model demo-v1" || len(c.Env) != 1 || c.Env[0] != "DEMO_FLAG=yes" {
				t.Fatalf("unexpected discovered demo CLI: %+v", c)
			}
		}
	}
	if !foundDemo {
		t.Fatalf("expected demo harness in DiscoverCLIsWithRegistry, got %+v", clis)
	}

	// Rejection: missing config path or unknown flag.
	if err := Command([]string{"harnesses", "--harnesses", filepath.Join(t.TempDir(), "missing.json")}, nil, &out, &out); err == nil {
		t.Fatal("expected error for missing --harnesses file")
	}
	if err := Command([]string{"harnesses", "--bogus"}, nil, &out, &out); err == nil {
		t.Fatal("expected error for unknown harnesses flag")
	}
}

func TestMuxLaunchTasksResolvesRegisteredHarness(t *testing.T) {
	repo := initTestGitRepo(t)
	markerFile := filepath.Join(t.TempDir(), "launched.txt")
	binDir := t.TempDir()
	workerBin := filepath.Join(binDir, "fake-harness-worker")
	script := "#!/bin/sh\nprintf 'ARGS=%s|CUSTOM=%s|TASK=%s\\n' \"$*\" \"$CUSTOM_VAR\" \"$BEAN_TASK_ID\" > " + markerFile + "\n"
	if err := os.WriteFile(workerBin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	reg := NewHarnessRegistry()
	if err := reg.MergeJSON([]byte(`{
		"harnesses": [{
			"id": "fakeworker",
			"label": "Fake Worker",
			"command": "fake-harness-worker",
			"args": ["--mode", "auto"],
			"model_flag": "--model",
			"default_model": "m-flash",
			"env": {"CUSTOM_VAR": "from-harness"}
		}]
	}`)); err != nil {
		t.Fatal(err)
	}

	backend := NewMemoryDispatchBackend()
	app := &muxApp{
		dir:      repo,
		registry: reg,
		backend:  backend,
		rows:     24,
		cols:     80,
		redrawCh: make(chan struct{}, 1),
	}
	defer func() {
		app.closeAll()
		if app.worktreeRoot != "" {
			_ = os.RemoveAll(app.worktreeRoot)
		}
	}()

	plan := DispatchPlan{
		Goal: "Test harness dispatch",
		Tasks: []DispatchTask{
			{ID: "t1", Title: "Run fake worker", Brief: "Do work", Worker: "fakeworker"},
		},
	}
	submitted, err := backend.SubmitPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	approved, err := backend.ApprovePlan(submitted.ID)
	if err != nil {
		t.Fatal(err)
	}

	n, err := app.launchTasksLocked(approved.ID, approved.ReadyTasks(nil))
	if err != nil || n != 1 {
		t.Fatalf("launchTasksLocked: n=%d err=%v (plan=%s)", n, err, submitted.ID)
	}
	if len(app.sessions) != 1 || app.sessions[0].Name != "t1 (Fake Worker)" {
		t.Fatalf("expected session named with harness label, got %+v", app.sessions)
	}

	deadline := time.Now().Add(3 * time.Second)
	var content string
	for time.Now().Before(deadline) {
		if raw, readErr := os.ReadFile(markerFile); readErr == nil && len(raw) > 0 {
			content = strings.TrimSpace(string(raw))
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	want := "ARGS=--mode auto --model m-flash|CUSTOM=from-harness|TASK=t1"
	if content != want {
		t.Fatalf("worker did not receive resolved harness argv/env/BEAN_TASK_ID: got %q want %q", content, want)
	}
}
