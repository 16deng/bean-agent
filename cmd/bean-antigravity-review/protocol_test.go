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
	fixtureReason  = "The patch updates both approved files and the recorded check passed."
	fixtureResult  = `{"candidate_digest":"` + fixtureDigest + `","verdict":"approve","reason":"` + fixtureReason + `"}`
	fixtureRequest = `{
  "role":"review", "issue":4, "attempt":2, "goal":"Update the example",
  "instructions":"Review the exact candidate. Return JSON containing verdict and reason.",
  "ticket":{"id":"example","title":"Example","agent":"builder","brief":"Update example files","read":["README.md"],"write":["a.txt","b.txt"],"knowledge":["rules.md"],"depends":["prepare"],"checks":["unit"]},
  "candidate_digest":"` + fixtureDigest + `",
  "patch":"diff --git a/a.txt b/a.txt\n-old\n+new\ndiff --git a/b.txt b/b.txt\n-one\n+two\n",
  "tests":[{"name":"unit","exit":0,"output":"PASS\n"}],
  "comments":[{"ticket":"example","text":"Keep the original formatting.","mentions":["antigravity"],"at":"2026-12-11T02:00:00Z"},{"ticket":"","text":"Use the recorded checks for the whole issue.","mentions":["antigravity"],"at":"2026-12-11T02:01:00Z"}]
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

func TestAntigravityReviewCommand(t *testing.T) {
	adapter, agy := fixtureBinaries(t)
	for _, tc := range []struct {
		model, stdin, wantError string
	}{
		{"fixture-ok", fixtureRequest, ""},
		{"fixture-symlink-temp", fixtureRequest, ""},
		{"fixture-exit", fixtureRequest, "Antigravity did not exit successfully"},
		{"fixture-tool", fixtureRequest, errTool.Error()},
		{"fixture-mismatch", fixtureRequest, errDecision.Error()},
		{"fixture-cancel", fixtureRequest, errEvent.Error()},
		{"fixture-overflow", fixtureRequest, errEventLimit.Error()},
		{"fixture-refuse-role", strings.Replace(fixtureRequest, `"role":"review"`, `"role":"development"`, 1), errRequest.Error()},
		{"fixture-refuse-discussion", strings.Replace(fixtureRequest, `"role":"review"`, `"role":"review","discussion":[{"text":"synthetic internal discussion"}]`, 1), errRequest.Error()},
		{"fixture-refuse-files", strings.Replace(fixtureRequest, `"role":"review"`, `"role":"review","files":{"private.md":"synthetic private text"}`, 1), errRequest.Error()},
		{"fixture-refuse-ticket", strings.Replace(fixtureRequest, `"id":"example"`, `"id":"example","extra":{"text":"synthetic ticket metadata"}`, 1), errRequest.Error()},
		{"fixture-refuse-test", strings.Replace(fixtureRequest, `"name":"unit"`, `"name":"unit","extra":{"text":"synthetic check metadata"}`, 1), errRequest.Error()},
		{"fixture-refuse-comment", strings.Replace(fixtureRequest, `"ticket":"example"`, `"ticket":"example","extra":{"text":"synthetic comment metadata"}`, 1), errRequest.Error()},
		{"fixture-refuse-other-ticket-comment", strings.Replace(fixtureRequest, `"ticket":"example"`, `"ticket":"other-task"`, 1), errRequest.Error()},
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
				want, _ := json.Marshal(reply{Session: fixtureSession, Text: `{"verdict":"approve","reason":"` + fixtureReason + `"}`})
				if err != nil || stderr.Len() != 0 || !bytes.Equal(stdout, append(want, '\n')) {
					t.Fatalf("want a single Workspace reply, got stdout=%q stderr=%q err=%v", stdout, stderr.String(), err)
				}
			}
			files, err := os.ReadDir(temp)
			if err != nil || len(files) != 0 {
				t.Fatalf("adapter did not clean its private directory: %v (%d entries)", err, len(files))
			}
		})
	}
}

func TestAntigravityReviewKeyOnlyEnv(t *testing.T) {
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

func TestAntigravityReviewRequestShape(t *testing.T) {
	for name, request := range map[string]string{
		"unreadable":     "{\"role\":",
		"two objects":    fixtureRequest + "{}",
		"ambiguous role": strings.Replace(fixtureRequest, `"role":"review"`, `"role":"development","role":"review"`, 1),
		"invalid digest": strings.Replace(fixtureRequest, fixtureDigest, strings.ToUpper(fixtureDigest), 1),
		"missing exit":   strings.Replace(fixtureRequest, `,"exit":0`, "", 1),
		"missing patch":  strings.Replace(fixtureRequest, `"patch":`, `"unrelated":`, 1),
		"missing ticket": strings.Replace(fixtureRequest, `"ticket":{`, `"unrelated":{`, 1),
		"oversized":      fixtureRequest + strings.Repeat(" ", maxWorkspaceBytes),
	} {
		t.Run(name, func(t *testing.T) {
			body, digest, err := reviewPrompt(t.Context(), strings.NewReader(request))
			if err != errRequest || len(body) != 0 || digest != "" {
				t.Fatal("invalid request reached the model prompt")
			}
		})
	}
}

func TestAntigravityReviewEventBinding(t *testing.T) {
	const cwd, model = "/tmp/fixture-work", "fixture-model"
	good := fakeEvents(cwd, model, "", fixtureSession, "SUCCESS", fixtureResult)
	for name, stream := range map[string]string{
		"missing init":       good[strings.IndexByte(good, '\n')+1:],
		"truncated end":      strings.TrimSuffix(good, "\n"),
		"extra stdout":       good + "extra\n",
		"wrong cwd":          strings.Replace(good, cwd, "/tmp/other", 1),
		"wrong model":        strings.Replace(good, model, "other-model", 1),
		"unsafe permissions": strings.Replace(good, "request-review", "always-proceed", 1),
		"mismatched session": fakeEvents(cwd, model, "", "00000000-0000-0000-0000-000000000000", "SUCCESS", fixtureResult),
		"unknown event":      fakeEvents(cwd, model, "{\"event\":\"tool_use\"}\n", fixtureSession, "SUCCESS", fixtureResult),
		"ambiguous status":   strings.Replace(good, `"status":"SUCCESS"`, `"status":"ERROR","status":"SUCCESS"`, 1),
		"malformed verdict":  fakeEvents(cwd, model, "", fixtureSession, "SUCCESS", strings.Replace(fixtureResult, "approve", "accepted", 1)),
	} {
		t.Run(name, func(t *testing.T) {
			answer, err := parseEvents([]byte(stream), cwd, model, fixtureDigest)
			if err == nil || answer != (reply{}) {
				t.Fatal("unverified reply was surfaced")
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
	content, ok := strings.CutPrefix(input.Message.Content, reviewInstructions)
	var got, sent any
	if !ok || json.Unmarshal([]byte(content), &got) != nil || json.Unmarshal([]byte(fixtureRequest), &sent) != nil || !reflect.DeepEqual(got, sent) {
		return 96
	}
	// Raw diagnostics must never be part of either adapter success or errors.
	fmt.Fprintln(os.Stderr, "synthetic diagnostic with secret-like content")
	var extra string
	status, response := "SUCCESS", fixtureResult
	switch model {
	case "fixture-tool":
		extra = fmt.Sprintf("{\"event\":\"step_update\",\"step_update\":{\"conversation_id\":%q,\"step_type\":\"tool\",\"state\":\"DONE\",\"tool_name\":\"view_file\"}}\n", fixtureSession)
	case "fixture-mismatch":
		response = strings.Replace(response, fixtureDigest, strings.Repeat("b", 64), 1)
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
