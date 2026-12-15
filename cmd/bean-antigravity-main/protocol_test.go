package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const (
	fixtureSession    = "867cce22-a07a-4b4c-bf98-cdcc8b111f73"
	fixtureDigest     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	fixtureDiscussion = "We can scope this change to a single narrow ticket and verify it with go test."
	fixturePlan       = `{"goal":"Add greeting helper","tickets":[{"id":"greet","title":"Add greeting","brief":"Implement Greet in greet.go","agent":"codebuddy","read":["README.md"],"write":["greet.go","greet_test.go"],"checks":["unit"]}]}`
	fixtureSummary    = "The reviewed patch adds greet.go and greet_test.go, and the unit check passed. Ready for owner acceptance."

	fixtureDiscussionRequest = `{
  "role":"discussion",
  "instructions":"You are the main BeanAgent coordinator. Discuss the user's requirements.",
  "issue":2,
  "goal":"Previous goal",
  "discussion":[{"role":"user","text":"Let us plan a greeting helper.","at":"2026-12-15T02:00:00Z"}],
  "files":{"README.md":"# Demo\n"},
  "catalogue":["README.md"],
  "agents":["antigravity","codebuddy","reviewer"],
  "checks":["unit"],
  "knowledge_paths":["docs/rules.md"],
  "prior_feedback":"Current issue phase: accepted. Done."
}` + "\n"

	fixturePlanningRequest = `{
  "role":"planning",
  "instructions":"You are the main BeanAgent coordinator. Return only JSON with goal and tickets.",
  "discussion":[{"role":"user","text":"Split the greeting helper into one ticket for codebuddy.","at":"2026-12-15T02:00:00Z"},{"role":"main","text":"Understood.","at":"2026-12-15T02:00:05Z","session":"11111111-1111-1111-1111-111111111111"}],
  "files":{"README.md":"# Demo\n"},
  "catalogue":["README.md"],
  "agents":["antigravity","codebuddy","reviewer"],
  "checks":["unit"]
}` + "\n"

	fixtureSummaryRequest = `{
  "role":"summary",
  "issue":3,
  "goal":"Add greeting helper",
  "instructions":"Summarize the reviewed delivery and combined tests for the project owner.",
  "candidate_digest":"` + fixtureDigest + `",
  "patch":"diff --git a/greet.go b/greet.go\n+package demo\n",
  "tests":[{"name":"unit","exit":0,"output":"PASS\n"}],
  "comments":[{"ticket":"greet","text":"Approved after verifying tests.","at":"0001-01-01T00:00:00Z"}]
}` + "\n"
)

func TestMain(m *testing.M) {
	switch strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") {
	case "fixture-agy":
		os.Exit(fakeAgy())
	case "fixture-adapter":
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestAntigravityMainCommand(t *testing.T) {
	adapter, agy := fixtureBinaries(t)
	for _, tc := range []struct {
		model, stdin, wantText, wantError string
	}{
		{"fixture-discussion", fixtureDiscussionRequest, fixtureDiscussion, ""},
		{"fixture-planning", fixturePlanningRequest, fixturePlan, ""},
		{"fixture-planning-fenced", fixturePlanningRequest, fixturePlan, ""},
		{"fixture-summary", fixtureSummaryRequest, fixtureSummary, ""},
		{"fixture-symlink-temp", fixtureDiscussionRequest, fixtureDiscussion, ""},
		{"fixture-exit", fixtureDiscussionRequest, "", "Antigravity did not exit successfully"},
		{"fixture-tool", fixtureDiscussionRequest, "", errTool.Error()},
		{"fixture-cancel", fixtureDiscussionRequest, "", errEvent.Error()},
		{"fixture-overflow", fixtureDiscussionRequest, "", errEventLimit.Error()},
		{"fixture-bad-plan", fixturePlanningRequest, "", errReply.Error()},
		{"fixture-plan-extra-field", fixturePlanningRequest, "", errReply.Error()},
		{"fixture-empty-reply", fixtureDiscussionRequest, "", errReply.Error()},
		{"fixture-long-reply", fixtureDiscussionRequest, "", errReply.Error()},
		{"fixture-refuse-review", strings.Replace(fixtureDiscussionRequest, `"role":"discussion"`, `"role":"review"`, 1), "", errRequest.Error()},
		{"fixture-refuse-dev", strings.Replace(fixtureDiscussionRequest, `"role":"discussion"`, `"role":"development"`, 1), "", errRequest.Error()},
		{"fixture-refuse-patch-in-discussion", strings.Replace(fixtureDiscussionRequest, `"role":"discussion"`, `"role":"discussion","patch":"diff"`, 1), "", errRequest.Error()},
		{"fixture-refuse-files-in-summary", strings.Replace(fixtureSummaryRequest, `"role":"summary"`, `"role":"summary","files":{"a.txt":"secret"}`, 1), "", errRequest.Error()},
		{"fixture-refuse-bad-digest-in-summary", strings.Replace(fixtureSummaryRequest, fixtureDigest, "not-a-digest", 1), "", errRequest.Error()},
	} {
		t.Run(tc.model, func(t *testing.T) {
			temp := t.TempDir()
			if tc.model == "fixture-symlink-temp" {
				alias := filepath.Join(t.TempDir(), "temp-alias")
				if err := os.Symlink(temp, alias); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("directory symlink unavailable: %v", err)
					}
					t.Fatal(err)
				}
				temp = alias
			}
			cmd := exec.CommandContext(t.Context(), adapter, "--agy", agy, "--model", tc.model)
			cmd.Dir = t.TempDir()
			cmd.Env = []string{"TMPDIR=" + temp, "TMP=" + temp, "TEMP=" + temp,
				"UNRELATED_SECRET=must-not-reach-cli", "PATH=" + os.Getenv("PATH")}
			cmd.Stdin = strings.NewReader(tc.stdin)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if tc.wantError != "" {
				if err == nil {
					t.Fatalf("adapter succeeded unexpectedly: %q", stdout.String())
				}
				if stdout.Len() != 0 {
					t.Fatalf("failed adapter wrote stdout: %q", stdout.String())
				}
				if strings.TrimSpace(stderr.String()) != tc.wantError {
					t.Fatalf("stderr = %q, want %q", stderr.String(), tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("adapter failed: %v, stderr=%q", err, stderr.String())
			}
			var got reply
			if !decodeObject(bytes.TrimSuffix(stdout.Bytes(), []byte{'\n'}), &got, true) || !bytes.HasSuffix(stdout.Bytes(), []byte{'\n'}) {
				t.Fatalf("unexpected stdout: %q", stdout.String())
			}
			if got.Session != fixtureSession || got.Text != tc.wantText {
				t.Fatalf("reply = %+v, want session=%q text=%q", got, fixtureSession, tc.wantText)
			}
		})
	}
}

func TestAntigravityMainUsage(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"--agy", "relative/agy"},
		{"--agy", filepath.Join(t.TempDir(), "agy"), "--model", "bad model"},
		{"--agy", filepath.Join(t.TempDir(), "agy"), "extra"},
	} {
		var out bytes.Buffer
		if err := run(t.Context(), args, strings.NewReader(fixtureDiscussionRequest), &out); !errors.Is(err, errUsage) {
			t.Fatalf("run(%v) = %v, want %v", args, err, errUsage)
		}
	}
}

func fixtureBinaries(t *testing.T) (string, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	adapter := filepath.Join(dir, "fixture-adapter"+suffix)
	agy := filepath.Join(dir, "fixture-agy"+suffix)
	for _, dst := range []string{adapter, agy} {
		if err := os.Link(exe, dst); err != nil {
			src, err := os.ReadFile(exe)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dst, src, 0700); err != nil {
				t.Fatal(err)
			}
		}
	}
	return adapter, agy
}

func fakeAgy() int {
	if os.Getenv("UNRELATED_SECRET") != "" {
		fmt.Fprintln(os.Stderr, "unexpected secret env")
		return 11
	}
	args := os.Args[1:]
	model, settingsPath, logPath, err := checkAgyArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 12
	}
	rawSettings, err := os.ReadFile(settingsPath)
	if err != nil || string(rawSettings) != settings {
		fmt.Fprintln(os.Stderr, "unexpected settings")
		return 13
	}
	if filepath.Dir(settingsPath) != filepath.Dir(logPath) {
		fmt.Fprintln(os.Stderr, "unexpected log path")
		return 14
	}
	entries, err := os.ReadDir(".")
	if err != nil || len(entries) != 0 {
		fmt.Fprintln(os.Stderr, "work directory is not empty")
		return 15
	}
	cwd, err := os.Getwd()
	if err != nil {
		return 16
	}
	stdin, err := io.ReadAll(os.Stdin)
	if err != nil || !bytes.HasSuffix(stdin, []byte{'\n'}) {
		return 17
	}
	var wire struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if !decodeObject(bytes.TrimSuffix(stdin, []byte{'\n'}), &wire, true) || wire.Event != "user" {
		return 18
	}
	if strings.HasPrefix(model, "fixture-refuse-") {
		fmt.Fprintln(os.Stderr, "refused request reached CLI")
		return 19
	}
	switch model {
	case "fixture-exit":
		return 20
	case "fixture-overflow":
		chunk := strings.Repeat("x", 64*1024) + "\n"
		for range 200 {
			_, _ = io.WriteString(os.Stdout, chunk)
		}
		return 0
	}
	initEvent, _ := json.Marshal(map[string]any{
		"event":           "init",
		"conversation_id": fixtureSession,
		"init": map[string]any{
			"cwd":             cwd,
			"permission_mode": "request-review",
			"model":           model,
		},
	})
	stepEvent := map[string]any{
		"event":           "step_update",
		"conversation_id": fixtureSession,
		"step_update": map[string]any{
			"conversation_id": fixtureSession,
			"step_type":       "agent_response",
			"state":           "DONE",
		},
	}
	if model == "fixture-tool" {
		stepEvent["step_update"] = map[string]any{
			"conversation_id": fixtureSession,
			"step_type":       "tool",
			"state":           "DONE",
			"tool_name":       "read_file",
		}
	}
	stepBytes, _ := json.Marshal(stepEvent)

	status := "SUCCESS"
	responseText := fixtureDiscussion
	switch model {
	case "fixture-planning":
		responseText = fixturePlan
	case "fixture-planning-fenced":
		responseText = "```json\n" + fixturePlan + "\n```"
	case "fixture-summary":
		responseText = fixtureSummary
	case "fixture-cancel":
		status = "CANCELED"
	case "fixture-bad-plan":
		responseText = `{"goal":"Only goal","tickets":[]}`
	case "fixture-plan-extra-field":
		responseText = `{"goal":"Add greeting","extra":true,"tickets":[{"id":"greet","title":"Add greeting","brief":"Implement","agent":"codebuddy","write":["greet.go"]}]}`
	case "fixture-empty-reply":
		responseText = "   \n\t  "
	case "fixture-long-reply":
		responseText = strings.Repeat("a", maxReplyBytes+1)
	}
	resultBytes, _ := json.Marshal(map[string]any{
		"event":           "result",
		"conversation_id": fixtureSession,
		"result": map[string]any{
			"conversation_id": fixtureSession,
			"status":          status,
			"response":        responseText,
			"num_turns":       1,
		},
	})
	fmt.Fprintf(os.Stdout, "%s\n%s\n%s\n", initEvent, stepBytes, resultBytes)
	return 0
}

func checkAgyArgs(args []string) (model, settingsPath, logPath string, err error) {
	wantPrefix := []string{"--print", "", "--input-format", "stream-json", "--output-format", "stream-json", "--mode", "plan",
		"--sandbox", "--disable-slash-commands", "--settings"}
	if len(args) != len(wantPrefix)+7 || !reflect.DeepEqual(args[:len(wantPrefix)], wantPrefix) {
		return "", "", "", fmt.Errorf("unexpected argv: %q", args)
	}
	settingsPath = args[len(wantPrefix)]
	tail := args[len(wantPrefix)+1:]
	if !slices.Equal(tail[:2], []string{"--print-timeout", "390s"}) || tail[2] != "--log-file" || tail[4] != "--model" {
		return "", "", "", fmt.Errorf("unexpected tail argv: %q", tail)
	}
	return tail[5], settingsPath, tail[3], nil
}
