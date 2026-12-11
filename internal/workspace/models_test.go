package workspace

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestAgentModelProfileValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		agent Agent
	}{
		{"override flag on built-in", Agent{Kind: "claude", ModelFlag: "--model"}},
		{"invalid flag", Agent{Kind: "command", Command: "worker", ModelFlag: "--model=id"}},
		{"duplicate flag", Agent{Kind: "command", Command: "worker", ModelFlag: "--model", Args: []string{"-model=old"}}},
		{"end of options", Agent{Kind: "command", Command: "worker", ModelFlag: "--model", Args: []string{"--"}}},
		{"option as model", Agent{Kind: "command", Command: "worker", ModelFlag: "--model", Model: "--version"}},
		{"missing catalog executable", Agent{Kind: "codex", ModelsArgv: []string{""}}},
		{"protocol on built-in codex", Agent{Kind: "codex", Protocol: "ndjson"}},
		{"protocol on built-in claude", Agent{Kind: "claude", Protocol: "json"}},
		{"unknown command protocol", Agent{Kind: "command", Command: "worker", Protocol: "sse"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.agent.validate("worker"); err == nil {
				t.Fatal("accepted invalid profile")
			}
		})
	}
	for _, proto := range []string{"", "json", "ndjson"} {
		agent := Agent{Kind: "command", Command: "worker", Protocol: proto}
		if err := agent.validate("worker"); err != nil {
			t.Fatalf("rejected valid command protocol %q: %v", proto, err)
		}
	}
	legacy := Agent{Kind: "command", Command: "worker", Model: "ignored metadata", Args: []string{"--model", "pinned"}}
	if err := legacy.validate("worker"); err != nil || !slices.Equal(legacy.commandArgs(), legacy.Args) {
		t.Fatalf("legacy arguments changed: %v %v", legacy.commandArgs(), err)
	}
}

func TestWorkspaceSelectsModelForNewPlans(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("workspace state locks require Linux or macOS")
	}
	ctx := t.Context()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "Fixture base"},
	} {
		if _, err := git(ctx, repo, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	store, err := initStore(ctx, repo, filepath.Join(root, "state"), Config{
		Main: "legacy", Reviewer: "legacy",
		Agents: map[string]Agent{"legacy": {Kind: "command", Command: "/bin/true"}},
		Checks: map[string]Check{"check": {Argv: []string{"/bin/true"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	base, err := head(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "fixture")
	if err := os.WriteFile(program, []byte(`#!/bin/sh
set -eu
test -z "$(ls -A)"
case "$1" in
  list) test -z "$(cat)"; printf 'fixture/first\r\nfixture/second\r\n' ;;
  invalid-list) printf '\033[2J'; exit 0 ;;
  work)
    test "$#" -eq 3 && test "$2" = "--model"
    case "$(cat)" in *'"role":"development"'*) ;; *) exit 7 ;; esac
    printf '{"session":"native-fixture","text":"%s"}\n' "$3"
    ;;
  *) exit 8 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	var stdout, diagnostics bytes.Buffer
	run := func(args ...string) (string, error) {
		t.Helper()
		stdout.Reset()
		diagnostics.Reset()
		err := Command(append([]string{"--state", store.Dir}, args...), nil, &stdout, &diagnostics)
		return stdout.String(), err
	}
	command := func(args ...string) string {
		t.Helper()
		text, err := run(args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return text
	}
	profilePath := filepath.Join(root, "worker.json")
	profile := Agent{Kind: "command", Command: program, Model: "fixture/first", ModelFlag: "--model",
		Args: []string{"work"}, ModelsArgv: []string{program, "list"}}
	if err := atomicJSON(root, profilePath, profile); err != nil {
		t.Fatal(err)
	}
	command("set-agent", "worker", profilePath)
	if got := command("models", "worker"); got != "fixture/first\nfixture/second\n" {
		t.Fatalf("unexpected catalog: %q", got)
	}
	profile.ModelsArgv[1] = "invalid-list"
	if err := atomicJSON(root, profilePath, profile); err != nil {
		t.Fatal(err)
	}
	command("set-agent", "invalid", profilePath)
	if got, err := run("models", "invalid"); got != "" || err == nil {
		t.Fatalf("unsafe catalog: output=%q err=%v", got, err)
	}
	if got, err := run("models", "legacy"); got != "" || err == nil {
		t.Fatalf("missing catalog: output=%q err=%v", got, err)
	}
	if _, err := run("use-model", "legacy", "fixture/first"); err == nil {
		t.Fatal("unconfigured command adapter accepted a model override")
	}
	if _, err := run("use-model", "worker", "-option"); err == nil {
		t.Fatal("invalid model accepted")
	}
	read := func() State {
		t.Helper()
		state, err := store.read()
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	draft := func() Issue {
		t.Helper()
		state := read()
		issue, err := store.putPlan(&state, base, Proposal{Goal: "One synthetic change", Tickets: []Ticket{{
			ID: "change", Title: "Change", Agent: "worker", Brief: "Create a text file", Write: []string{"result.txt"},
		}}}, "planner")
		if err != nil {
			t.Fatal(err)
		}
		return issue
	}
	initial := draft()
	const secondModel = "fixture/second model; literal"
	command("use-model", "worker", secondModel)
	if _, err := run("approve", initial.Digest); err == nil || !strings.Contains(err.Error(), "configuration changed") {
		t.Fatalf("stale plan approval: %v", err)
	}
	approved := draft()
	command("approve", approved.Digest)
	command("use-model", "worker", "--default")
	state := read()
	if state.Config.Agents["worker"].Model != "" || state.Issues[0].Plan.Config.Agents["worker"].Model != "fixture/first" {
		t.Fatalf("current model or original draft was not preserved: %+v", state.Config.Agents["worker"])
	}
	jobs, err := store.claim(t.Context(), 0)
	if err != nil || len(jobs) != 1 || jobs[0].issue.Digest != approved.Digest {
		t.Fatalf("approved task not claimed: %v %v", jobs, err)
	}
	agent := jobs[0].issue.Plan.Config.Agents["worker"]
	answer, err := callAgent(ctx, agent, request{Role: "development"})
	if err != nil || answer.Session != "native-fixture" || answer.Text != secondModel {
		t.Fatalf("approved model did not reach adapter as one argument: %+v %v", answer, err)
	}
}
