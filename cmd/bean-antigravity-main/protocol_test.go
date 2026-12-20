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
	fixtureSession = "867cce22-a07a-4b4c-bf98-cdcc8b111f73"
	fixtureDigest  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	fixtureDiscussionRequest = `{
  "role":"discussion",
  "instructions":"You are the main BeanAgent coordinator. Discuss the user's requirements using the selected project context.",
  "discussion":[{"role":"user","text":"Let us update the greeting module.","at":"2026-12-15T02:00:00Z"}],
  "files":{"README.md":"# Demo\n"},
  "catalogue":["README.md","greeting.go"],
  "agents":["antigravity","builder","reviewer"],
  "checks":["unit"],
  "knowledge_paths":["docs/rules.md"]
}` + "\n"

	fixturePlanningRequest = `{
  "role":"planning",
  "instructions":"You are the main BeanAgent coordinator. Return only JSON containing goal and tickets.",
  "issue":2,
  "goal":"Previous goal",
  "prior_feedback":"Current issue phase: accepted. Done.",
  "discussion":[{"role":"user","text":"Split the greeting update into one ticket.","at":"2026-12-15T02:01:00Z","session":"prev-session"}],
  "files":{"README.md":"# Demo\n"},
  "catalogue":["README.md","greeting.go"],
  "agents":["antigravity","builder","reviewer"],
  "checks":["unit"],
  "knowledge_paths":["docs/rules.md"]
}` + "\n"

	fixtureSummaryRequest = `{
  "role":"summary",
  "issue":4,
  "goal":"Update the greeting module",
  "instructions":"Summarize the reviewed delivery and combined tests for the project owner.",
  "candidate_digest":"` + fixtureDigest + `",
  "patch":"diff --git a/greeting.go b/greeting.go\n-old\n+new\n",
  "tests":[{"name":"unit","exit":0,"output":"PASS\n"}],
  "comments":[{"ticket":"greeting","text":"Looks good.","at":"0001-01-01T00:00:00Z"}]
}` + "\n"

	fixtureDiscussionResult = "We can update greeting.go and verify it with the unit check."
	fixturePlanResult       = `{"goal":"Update greeting","tickets":[{"id":"greeting","title":"Update greeting","brief":"Change greeting output","agent":"builder","read":["README.md"],"write":["greeting.go"],"knowledge":["docs/rules.md"],"checks":["unit"]}]}`
	fixtureSummaryResult    = "Reviewed delivery passed unit checks. Please review and accept."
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
		{"fixture-discussion", fixtureDiscussionRequest, fixtureDiscussionResult, ""},
		{"fixture-planning", fixturePlanningRequest, fixturePlanResult, ""},
		{"fixture-planning-fenced", fixturePlanningRequest, fixturePlanResult, ""},
		{"fixture-summary", fixtureSummaryRequest, fixtureSummaryResult, ""},
		{"fixture-symlink-temp", fixtureDiscussionRequest, fixtureDiscussionResult, ""},
		{"fixture-exit", fixtureDiscussionRequest, "", "Antigravity did not exit successfully"},
		{"fixture-tool", fixtureDiscussionRequest, "", errTool.Error()},
		{"fixture-bad-plan", fixturePlanningRequest, "", errReply.Error()},
		{"fixture-empty-reply", fixtureDiscussionRequest, "", errReply.Error()},
		{"fixture-oversized-reply", fixtureSummaryRequest, "", errReply.Error()},
		{"fixture-cancel", fixtureDiscussionRequest, "", errEvent.Error()},
		{"fixture-overflow", fixtureDiscussionRequest, "", errEventLimit.Error()},
		{"fixture-refuse-review", strings.Replace(fixtureSummaryRequest, `"role":"summary"`, `"role":"review"`, 1), "", errRequest.Error()},
		{"fixture-refuse-development", strings.Replace(fixtureDiscussionRequest, `"role":"discussion"`, `"role":"development"`, 1), "", errRequest.Error()},
		{"fixture-refuse-discussion-patch", strings.Replace(fixtureDiscussionRequest, `"role":"discussion"`, `"role":"discussion","patch":"diff"`, 1), "", errRequest.Error()},
		{"fixture-refuse-summary-files", strings.Replace(fixtureSummaryRequest, `"role":"summary"`, `"role":"summary","files":{"secret.md":"private"}`, 1), "", errRequest.Error()},
		{"fixture-refuse-summary-discussion", strings.Replace(fixtureSummaryRequest, `"role":"summary"`, `"role":"summary","discussion":[]`, 1), "", errRequest.Error()},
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
				"OPENAI_API_KEY=synthetic-openai-key", "GEMINI_API_KEY=synthetic-google-key", "CODEBUDDY_API_KEY=synthetic-codebuddy-key"}
			cmd.Stdin = strings.NewReader(tc.stdin)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			stdout, err := cmd.Output()
			if tc.wantError != "" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(stdout) != 0 || stderr.String() != tc.wantError+"\n" {
					t.Fatalf("want exit 1, empty stdout and %q, got %v, %d bytes and %q", tc.wantError, err, len(stdout), stderr.String())
				}
			} else {
				want, _ := json.Marshal(reply{Session: fixtureSession, Text: tc.wantText})
				if err != nil || stderr.Len() != 0 || !bytes.Equal(stdout, append(want, '\n')) {
					t.Fatalf("want a single Workspace reply %q, got stdout=%q stderr=%q err=%v", want, stdout, stderr.String(), err)
				}
			}
			files, err := os.ReadDir(temp)
			if err != nil || len(files) != 0 {
				t.Fatalf("adapter did not clean its private directory: %v (%d entries)", err, len(files))
			}
		})
	}
}

func TestAntigravityMainUsage(t *testing.T) {
	for name, args := range map[string][]string{
		"missing agy":    nil,
		"relative agy":   {"--agy", "agy"},
		"invalid model":  {"--agy", "/usr/bin/agy", "--model", "bad model"},
		"extra argument": {"--agy", "/usr/bin/agy", "extra"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if err := run(t.Context(), args, strings.NewReader(fixtureDiscussionRequest), &out); !errors.Is(err, errUsage) || out.Len() != 0 {
				t.Fatalf("want errUsage and empty stdout, got err=%v out=%q", err, out.String())
			}
		})
	}
}

func TestAntigravityMainKeyOnlyEnv(t *testing.T) {
	for _, name := range cliEnvNames {
		t.Setenv(name, "synthetic-setting")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("OPENAI_API_KEY", "synthetic-openai-key")
	if env := cliEnv(); env == nil || len(env) != 0 {
		t.Fatal("credentials-only environment must produce an explicit empty child environment")
	}
}

func TestAntigravityMainRequestShape(t *testing.T) {
	for name, request := range map[string]string{
		"unreadable":           "{\"role\":",
		"two objects":          fixtureDiscussionRequest + "{}",
		"ambiguous role":       strings.Replace(fixtureDiscussionRequest, `"role":"discussion"`, `"role":"review","role":"discussion"`, 1),
		"empty discussion":     strings.Replace(fixtureDiscussionRequest, `[{"role":"user","text":"Let us update the greeting module.","at":"2026-12-15T02:00:00Z"}]`, `[]`, 1),
		"missing agents":       strings.Replace(fixtureDiscussionRequest, `"agents":["antigravity","builder","reviewer"],`, "", 1),
		"goal without issue":   strings.Replace(fixtureDiscussionRequest, `"role":"discussion",`, `"role":"discussion","goal":"orphan",`, 1),
		"issue without goal":   strings.Replace(fixtureDiscussionRequest, `"role":"discussion",`, `"role":"discussion","issue":1,`, 1),
		"invalid digest":       strings.Replace(fixtureSummaryRequest, fixtureDigest, strings.ToUpper(fixtureDigest), 1),
		"missing patch":        strings.Replace(fixtureSummaryRequest, `"patch":`, `"unrelated":`, 1),
		"missing test exit":    strings.Replace(fixtureSummaryRequest, `,"exit":0`, "", 1),
		"empty comment ticket": strings.Replace(fixtureSummaryRequest, `"ticket":"greeting"`, `"ticket":""`, 1),
		"oversized":            fixtureDiscussionRequest + strings.Repeat(" ", maxWorkspaceBytes),
	} {
		t.Run(name, func(t *testing.T) {
			body, role, err := mainPrompt(t.Context(), strings.NewReader(request))
			if err != errRequest || len(body) != 0 || role != "" {
				t.Fatalf("invalid request reached the model prompt: role=%q err=%v", role, err)
			}
		})
	}
}

func TestAntigravityMainSummaryWithoutChecks(t *testing.T) {
	noTests := strings.Replace(fixtureSummaryRequest, `"tests":[{"name":"unit","exit":0,"output":"PASS\n"}],`, "", 1)
	body, role, err := mainPrompt(t.Context(), strings.NewReader(noTests))
	if err != nil || role != "summary" || len(body) == 0 {
		t.Fatalf("summary without checks should be valid: role=%q err=%v", role, err)
	}
}

func TestAntigravityMainEventBinding(t *testing.T) {
	const cwd, model = "/tmp/fixture-work", "fixture-model"
	good := fakeEvents(cwd, model, "", fixtureSession, "SUCCESS", fixtureDiscussionResult)
	for name, stream := range map[string]string{
		"missing init":       good[strings.IndexByte(good, '\n')+1:],
		"truncated end":      strings.TrimSuffix(good, "\n"),
		"extra stdout":       good + "extra\n",
		"wrong cwd":          strings.Replace(good, cwd, "/tmp/other", 1),
		"wrong model":        strings.Replace(good, model, "other-model", 1),
		"unsafe permissions": strings.Replace(good, "request-review", "always-proceed", 1),
		"mismatched session": fakeEvents(cwd, model, "", "00000000-0000-0000-0000-000000000000", "SUCCESS", fixtureDiscussionResult),
		"unknown event":      fakeEvents(cwd, model, "{\"event\":\"tool_use\"}\n", fixtureSession, "SUCCESS", fixtureDiscussionResult),
		"ambiguous status":   strings.Replace(good, `"status":"SUCCESS"`, `"status":"ERROR","status":"SUCCESS"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			answer, err := parseEvents([]byte(stream), cwd, model, "discussion")
			if err == nil || answer != (reply{}) {
				t.Fatal("unverified reply was surfaced")
			}
		})
	}
}

func TestAntigravityMainPlanValidation(t *testing.T) {
	for name, response := range map[string]string{
		"not json":      "plain text plan",
		"empty goal":    `{"goal":" ","tickets":[{"id":"a","title":"t","brief":"b","agent":"builder","write":["a.go"]}]}`,
		"empty tickets": `{"goal":"g","tickets":[]}`,
		"missing write": `{"goal":"g","tickets":[{"id":"a","title":"t","brief":"b","agent":"builder","write":[]}]}`,
		"unknown field": `{"goal":"g","extra":true,"tickets":[{"id":"a","title":"t","brief":"b","agent":"builder","write":["a.go"]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if answer, err := mainReply(fixtureSession, "planning", response); err != errReply || answer != (reply{}) {
				t.Fatalf("invalid plan was accepted: answer=%+v err=%v", answer, err)
			}
		})
	}
}

func fixtureBinaries(t *testing.T) (string, string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	link := func(name string) string {
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		path := filepath.Join(dir, name)
		if os.Link(executable, path) != nil {
			binary, err := os.ReadFile(executable)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, binary, 0700); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	return link("fixture-adapter"), link("fixture-agy")
}

func fakeAgy() int {
	cwd, err := os.Getwd()
	if err != nil || len(os.Args) < 3 {
		return 91
	}
	model := os.Args[len(os.Args)-1]
	if strings.HasPrefix(model, "fixture-refuse-") {
		// The parent test checks that a refused request never starts this process.
		if os.WriteFile(filepath.Join(os.TempDir(), "unexpected-launch"), []byte(model), 0600) != nil {
			return 97
		}
		return 98
	}
	root := filepath.Dir(cwd)
	settingsPath := filepath.Join(root, "settings.json")
	want := []string{"--print", "", "--input-format", "stream-json", "--output-format", "stream-json", "--mode", "plan",
		"--sandbox", "--disable-slash-commands", "--settings", settingsPath, "--print-timeout", "390s",
		"--log-file", filepath.Join(root, "agy.log"), "--model", model}
	if !slices.Equal(os.Args[1:], want) || os.Getenv("OPENAI_API_KEY") != "" ||
		os.Getenv("GEMINI_API_KEY") != "" || os.Getenv("CODEBUDDY_API_KEY") != "" {
		return 92
	}
	files, err := os.ReadDir(cwd)
	if err != nil || len(files) != 0 {
		return 93
	}
	data, err := os.ReadFile(settingsPath)
	var config struct {
		ToolPermission string `json:"toolPermission"`
		Permissions    struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
	}
	denied := []string{"command(*)", "unsandboxed(*)", "read_file(*)", "write_file(*)", "read_url(*)", "execute_url(*)", "download_url(*)", "mcp(*)"}
	if err != nil || json.Unmarshal(data, &config) != nil || config.ToolPermission != "request-review" || !slices.Equal(config.Permissions.Deny, denied) {
		return 94
	}
	if runtime.GOOS != "windows" {
		directory, dirErr := os.Stat(cwd)
		configFile, fileErr := os.Stat(settingsPath)
		if dirErr != nil || fileErr != nil || directory.Mode().Perm() != 0700 || configFile.Mode().Perm() != 0600 {
			return 95
		}
	}
	var input struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	wire, err := io.ReadAll(os.Stdin)
	if err != nil || bytes.Count(wire, []byte{'\n'}) != 1 || !bytes.HasSuffix(wire, []byte{'\n'}) ||
		json.Unmarshal(wire, &input) != nil || input.Event != "user" {
		return 96
	}
	expectedPrefix, expectedJSON := discussionInstructions, fixtureDiscussionRequest
	switch model {
	case "fixture-planning", "fixture-planning-fenced", "fixture-bad-plan":
		expectedPrefix, expectedJSON = planningInstructions, fixturePlanningRequest
	case "fixture-summary", "fixture-oversized-reply":
		expectedPrefix, expectedJSON = summaryInstructions, fixtureSummaryRequest
	}
	content, ok := strings.CutPrefix(input.Message.Content, expectedPrefix)
	var got, sent any
	if !ok || json.Unmarshal([]byte(content), &got) != nil || json.Unmarshal([]byte(expectedJSON), &sent) != nil || !reflect.DeepEqual(got, sent) {
		return 96
	}
	// Raw diagnostics must never be part of either adapter success or errors.
	fmt.Fprintln(os.Stderr, "synthetic diagnostic with secret-like content")
	var extra string
	status, response := "SUCCESS", fixtureDiscussionResult
	switch model {
	case "fixture-planning":
		response = fixturePlanResult
	case "fixture-planning-fenced":
		response = "```json\n" + fixturePlanResult + "\n```"
	case "fixture-summary":
		response = fixtureSummaryResult
	case "fixture-tool":
		extra = fmt.Sprintf("{\"event\":\"step_update\",\"step_update\":{\"conversation_id\":%q,\"step_type\":\"tool\",\"state\":\"DONE\",\"tool_name\":\"view_file\"}}\n", fixtureSession)
	case "fixture-bad-plan":
		response = `{"goal":"missing tickets"}`
	case "fixture-empty-reply":
		response = "   "
	case "fixture-oversized-reply":
		response = strings.Repeat("a", maxReplyBytes+1)
	case "fixture-cancel":
		status = "CANCELLED"
	case "fixture-overflow":
		fmt.Fprint(os.Stdout, strings.Repeat("x", maxEventBytes+1))
		return 0
	}
	fmt.Fprint(os.Stdout, fakeEvents(cwd, model, extra, fixtureSession, status, response))
	if model == "fixture-exit" {
		return 5
	}
	return 0
}

func fakeEvents(cwd, model, extra, session, status, response string) string {
	return fmt.Sprintf(`{"event":"init","conversation_id":%q,"init":{"cwd":%q,"tools":["run_command"],"permission_mode":"request-review","model":%q}}
{"event":"step_update","step_update":{"conversation_id":%q,"step_index":0,"state":"DONE","step_type":"user_input"}}
%s{"event":"step_update","step_update":{"conversation_id":%q,"step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"partial only"}}
{"event":"result","result":{"conversation_id":%q,"status":%q,"num_turns":1,"response":%q}}
`, fixtureSession, cwd, model, fixtureSession, extra, fixtureSession, session, status, response)
}
