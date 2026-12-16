package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const sampleRequest = `{"role":"development","instructions":"Return the approved candidate","issue":3,"attempt":2,"goal":"success","ticket":{"id":"update-code","title":"Update","brief":"Selected changes","agent":"codebuddy","read":["docs/api.md"],"write":["source.go","new.go"],"knowledge":["rules.md"],"depends":["prepare"],"checks":["unit"]},"files":{"source.go":"selected 中文 data\n","docs/api.md":"selected docs","rules.md":"selected rules"},"comments":[
  {"ticket":"update-code","text":"Approved context","mentions":["codebuddy"],"at":"2026-12-11T00:00:00Z"},
  {"ticket":"","text":"Issue-wide context","mentions":["codebuddy"],"at":"2026-12-11T00:00:00Z"}
],"prior_feedback":"Use the new name","patch":"fixture previous patch","tests":[{"name":"unit","exit":0,"output":"fixture check"}]}`
const fixtureResult = `{"type":"result","subtype":"success","is_error":false,"session_id":"native-fixture-session","modelUsage":{"fixture":1},"result":"{\"changes\":[{\"path\":\"source.go\",\"content\":\"updated\"}]}"}`
const candidateText = `{"changes":[{"path":"source.go","content":"updated"}]}`

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch {
		case os.Args[1] == "worker-fixture":
			os.Args = append(os.Args[:1], os.Args[2:]...)
			main()
			os.Exit(0)
		case os.Args[1] == "--print", filepath.Base(os.Args[1]) == "fixture codebuddy.js":
			os.Exit(fixtureCLI(os.Args[1:]))
		}
	}
	os.Exit(m.Run())
}

func fixtureCLI(args []string) int {
	if filepath.Base(args[0]) == "fixture codebuddy.js" {
		if !filepath.IsAbs(args[0]) {
			return 90
		}
		args = args[1:]
	}
	want := []string{"--print", "--input-format", "text", "--output-format", "json", "--tools", "",
		"--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`, "--no-session-persistence", "--setting-sources", "none",
		"--settings", `{"disableAllHooks":true,"allowUntrustedFrontmatterHooks":false}`, "--permission-mode", "dontAsk", "--max-turns", "1",
		"--system-prompt", workerPrompt, "--model", "Fixture model", "--effort", "high"}
	if !reflect.DeepEqual(args, want) {
		return 91
	}
	if os.Getenv("CODEBUDDY_CODE_DISABLE_BACKGROUND_TASKS") != "1" || os.Getenv("CODEBUDDY_SKIP_BUILTIN_MARKETPLACE") != "1" ||
		os.Getenv("CODEBUDDY_DISABLE_FILE_LOGS") != "1" || os.Getenv("CODEBUDDY_AUTH_TOKEN") != "fixture-auth" ||
		os.Getenv("OPENAI_API_KEY") != "" || os.Getenv("ANTHROPIC_API_KEY") != "" || os.Getenv("NODE_OPTIONS") != "" {
		return 92
	}
	cwd, err := os.Getwd()
	files, readErr := os.ReadDir(".")
	if err != nil || readErr != nil || !strings.HasPrefix(filepath.Base(cwd), "bean-codebuddy-") || len(files) != 0 {
		return 93
	}
	var request developmentRequest
	raw, err := io.ReadAll(os.Stdin)
	if err != nil || json.Unmarshal(raw, &request) != nil {
		return 94
	}
	// Compare the full request, including revision context. Only the fixture goal varies.
	wantRequest := strings.Replace(sampleRequest, `"goal":"success"`, `"goal":"`+request.Goal+`"`, 1)
	var expected developmentRequest
	if json.Unmarshal([]byte(wantRequest), &expected) != nil || !reflect.DeepEqual(request, expected) {
		return 95
	}
	fmt.Fprintln(os.Stderr, "fixture-only-native-diagnostic")
	switch request.Goal {
	case "success":
		fmt.Fprintln(os.Stdout, fixtureResult)
	case "native error":
		fmt.Fprintln(os.Stdout, `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"fixture-only-native-diagnostic"}`)
	case "process error":
		fmt.Fprintln(os.Stdout, fixtureResult)
		return 7
	case "overflow":
		fmt.Fprint(os.Stdout, strings.Repeat("x", maxPayload+1))
	case "stall":
		time.Sleep(time.Minute)
	default:
		return 96
	}
	return 0
}

func fixtureConfig(t *testing.T) options {
	t.Helper()
	t.Setenv("CODEBUDDY_AUTH_TOKEN", "fixture-auth")
	t.Setenv("OPENAI_API_KEY", "fixture-unrelated-key")
	t.Setenv("ANTHROPIC_API_KEY", "fixture-unrelated-key")
	t.Setenv("NODE_OPTIONS", "--fixture-unrelated-option")
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return options{cli: program, model: "Fixture model", effort: "high"}
}

func withGoal(goal string) string {
	return strings.Replace(sampleRequest, `"goal":"success"`, `"goal":"`+goal+`"`, 1)
}

func runFixtureWorker(t *testing.T, cfg options, input string) ([]byte, string, error) {
	t.Helper()
	args := []string{"worker-fixture", "--cli", cfg.cli, "--model", cfg.model, "--effort", cfg.effort}
	if cfg.entry != "" {
		args = append(args, "--entry", cfg.entry)
	}
	cmd := exec.CommandContext(t.Context(), cfg.cli, args...)
	cmd.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	return stdout, stderr.String(), err
}

func TestWorkerRelaysApprovedRequest(t *testing.T) {
	cfg := fixtureConfig(t)
	t.Run("direct executable", func(t *testing.T) {
		stdout, stderr, err := runFixtureWorker(t, cfg, sampleRequest)
		if err != nil || stderr != "" {
			t.Fatalf("worker failed: %v %q", err, stderr)
		}
		assertReply(t, stdout)
	})
	t.Run("Node entry", func(t *testing.T) {
		cfg.entry = filepath.Join(t.TempDir(), "fixture codebuddy.js")
		if err := os.WriteFile(cfg.entry, []byte("// fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runFixtureWorker(t, cfg, sampleRequest)
		if err != nil || stderr != "" {
			t.Fatalf("worker failed: %v %q", err, stderr)
		}
		assertReply(t, stdout)
	})
}

func assertReply(t *testing.T, stdout []byte) {
	t.Helper()
	var got reply
	want := reply{Session: "native-fixture-session", Text: candidateText}
	if err := json.Unmarshal(stdout, &got); err != nil || got != want || bytes.Count(stdout, []byte{'\n'}) != 1 {
		t.Fatalf("incorrect worker receipt %q: %v", stdout, err)
	}
}

func TestWorkerFailureDoesNotEmitNativeOutput(t *testing.T) {
	cfg := fixtureConfig(t)
	for _, tt := range []struct{ goal, diagnostic string }{
		{"native error", errInvalidResult.Error()},
		{"process error", "CodeBuddy process did not complete successfully"},
		{"overflow", "CodeBuddy result exceeds the output limit"},
	} {
		t.Run(tt.goal, func(t *testing.T) {
			stdout, stderr, err := runFixtureWorker(t, cfg, withGoal(tt.goal))
			if err == nil || len(stdout) != 0 || stderr != tt.diagnostic+"\n" {
				t.Fatalf("wanted a bounded diagnostic, got %v, stdout=%d bytes, stderr=%q", err, len(stdout), stderr)
			}
		})
	}
}

func TestCodeBuddyCancellation(t *testing.T) {
	cfg := fixtureConfig(t)
	body, err := readRequest(strings.NewReader(withGoal("stall")))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	got, err := callCodeBuddy(ctx, cfg, body)
	if got != (reply{}) || err == nil || !strings.Contains(err.Error(), "canceled or exceeded") {
		t.Fatalf("canceled run returned %+v: %v", got, err)
	}
}

func TestWorkerRejectsCrossTicketCommentBeforeLaunching(t *testing.T) {
	cfg := fixtureConfig(t)
	input := strings.Replace(sampleRequest, `"ticket":"update-code"`, `"ticket":"other-task"`, 1)
	stdout, stderr, err := runFixtureWorker(t, cfg, input)
	if err == nil || len(stdout) != 0 || stderr != errInvalidRequest.Error()+"\n" {
		t.Fatalf("wanted input rejection before launch, got %v, stdout=%d bytes, stderr=%q", err, len(stdout), stderr)
	}
}

func TestReadRequestRefusesUnapprovedInput(t *testing.T) {
	for _, tt := range []struct{ name, from, to string }{
		{"role", `"role":"development"`, `"role":"review"`},
		{"issue", `"issue":3`, `"issue":0`},
		{"attempt", `"attempt":2`, `"attempt":0`},
		{"ticket ID", `"id":"update-code"`, `"id":"../secret"`},
		{"write empty", `"write":["source.go","new.go"]`, `"write":[]`},
		{"write traversal", `"write":["source.go","new.go"]`, `"write":["../secret","new.go"]`},
		{"duplicate write", `"write":["source.go","new.go"]`, `"write":["source.go","source.go"]`},
		{"unselected file", `"source.go":"selected`, `"secret.go":"selected`},
		{"cross-ticket comment", `"ticket":"update-code"`, `"ticket":"other-task"`},
		{"blank instructions", `"instructions":"Return the approved candidate"`, `"instructions":" "`},
		{"duplicate ticket write", `"write":["source.go","new.go"]`, `"write":["secret.go"],"write":["source.go","new.go"]`},
		{"duplicate role", `"role":"development"`, `"ROLE":"review","role":"development"`},
		{"private discussion", `"role":"development"`, `"role":"development","discussion":["private"]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := strings.Replace(sampleRequest, tt.from, tt.to, 1)
			if got, err := readRequest(strings.NewReader(data)); err == nil || got != nil {
				t.Fatalf("invalid request forwarded with exit error %v", err)
			}
		})
	}
	for _, data := range []string{"", sampleRequest + "{}", sampleRequest[:len(sampleRequest)-1], strings.Repeat(" ", maxPayload+1)} {
		if got, err := readRequest(strings.NewReader(data)); err == nil || got != nil {
			t.Fatal("incomplete or oversized request accepted")
		}
	}
}

func TestNativeResultAcceptsSingleObjectAndEventArray(t *testing.T) {
	want := reply{Session: "native-fixture-session", Text: candidateText}
	eventArray := `[{"type":"message","role":"user","content":[]},{"type":"message","role":"assistant","status":"completed"},` + fixtureResult + `]`
	for _, tt := range []struct{ name, data string }{
		{"single result object", fixtureResult},
		{"single-item array", "[" + fixtureResult + "]"},
		{"multi-event array", eventArray},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readNativeResult([]byte(tt.data))
			if err != nil || got != want {
				t.Fatalf("valid native success rejected: got=%+v err=%v", got, err)
			}
		})
	}
}

func TestNativeResultRequiresOneExplicitSuccess(t *testing.T) {
	for _, data := range []string{
		"native stdout prefix\n" + fixtureResult,
		"[]",
		`[{"type":"message","role":"assistant"}]`,
		"[" + fixtureResult + "," + fixtureResult + "]",
		"[" + fixtureResult + `,{"type":"message","role":"assistant"}]`,
		`[123,` + fixtureResult + `]`,
		"[" + strings.Replace(fixtureResult, `"is_error":false`, `"is_error":true`, 1) + "]",
		"[" + strings.Replace(fixtureResult, `"is_error":false`, `"is_error":true,"is_error":false`, 1) + "]",
		fixtureResult + "\n" + fixtureResult,
		fixtureResult[:len(fixtureResult)-1],
		strings.Replace(fixtureResult, `"is_error":false,`, "", 1),
		strings.Replace(fixtureResult, `"is_error":false`, `"is_error":true`, 1),
		strings.Replace(fixtureResult, `"is_error":false`, `"is_error":true,"is_error":false`, 1),
		strings.Replace(fixtureResult, `"is_error":false`, `"is_error":null`, 1),
		strings.Replace(fixtureResult, "native-fixture-session", "", 1),
		strings.Replace(fixtureResult, `"result":"{\"changes\":[{\"path\":\"source.go\",\"content\":\"updated\"}]}"`, `"result":" "`, 1),
	} {
		if got, err := readNativeResult([]byte(data)); err == nil || got != (reply{}) {
			t.Fatalf("invalid native success accepted: %q", data)
		}
	}
}
