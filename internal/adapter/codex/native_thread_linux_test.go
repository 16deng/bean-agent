//go:build linux

package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const syntheticProjectKey = "fixture-project-key"

func nativeFixtureDirectory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if protectedNativeParent(dir) {
		return dir
	}
	// Some user namespaces cannot identify the owner of the system temp
	// directory. A protected test checkout can host the fixture instead.
	current, err := os.Getwd()
	if err != nil || !protectedNativeParent(current) {
		t.Skip("set TMPDIR to a protected directory for the native thread fixture")
	}
	dir, err = os.MkdirTemp(current, ".bean-native-test-")
	if err != nil {
		t.Fatalf("create the native thread fixture in the protected checkout: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func nativeThreadFixture(t *testing.T) (Options, string) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	root := nativeFixtureDirectory(t)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "personal"))
	t.Setenv("OPENAI_API_KEY", syntheticProjectKey)
	if err := os.Mkdir(filepath.Join(root, "personal"), 0700); err != nil {
		t.Fatal(err)
	}
	canary, cli := filepath.Join(root, "unselected"), filepath.Join(root, "fake-codex")
	for path, body := range map[string]string{
		canary: "unselected",
		filepath.Join(root, "personal", "auth.json"): `{"fixture":"personal login"}`,
	} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(root, "wire.jsonl")
	const script = `
import json
import os
from pathlib import Path
import sys

mode = sys.argv[1]
home = Path(os.environ["CODEX_HOME"])
if mode == "--version":
    assert "OPENAI_API_KEY" not in os.environ
    print("codex fixture")
    sys.exit()
if mode == "sandbox":
    assert "OPENAI_API_KEY" not in os.environ
    if "/bin/cat" in sys.argv:
        sys.stdout.buffer.write(Path(sys.argv[-1]).read_bytes())
    else:
        print("DENIED")
    sys.exit()
assert mode == "app-server"
assert os.environ["OPENAI_API_KEY"] == KEY
assert not (home / "auth.json").exists()
config = (home / "config.toml").read_text()
assert KEY not in config
assert 'requires_openai_auth = false' in config
assert 'inherit = "none"' in config
remembered = home / "fixture-thread"
thread = "fixture-native-thread"
completed = False

def emit(**data):
    print(json.dumps(data), flush=True)

for line in sys.stdin:
    wire = json.loads(line)
    method, p = wire["method"], wire.get("params", {})
    with TRACE.open("a") as trace:
        trace.write(json.dumps({"method": method, "params": p, "bytes": len(line.encode())}) + "\n")
    if method == "initialize":
        emit(id=wire["id"], result={})
    if method in ("thread/start", "thread/resume"):
        assert p["modelProvider"] == "bean_project"
        assert p["permissions"] == "bean" and p["approvalPolicy"] == "never"
        assert p["runtimeWorkspaceRoots"] == [os.getcwd()] and p["cwd"] == os.getcwd()
        if method == "thread/start":
            assert p["ephemeral"] is False and p["environments"] == []
        else:
            assert p["excludeTurns"] is True and "history" not in p and "path" not in p
            if not remembered.exists() or p["threadId"] != remembered.read_text():
                emit(id=wire["id"], error={"code": -32602, "message": "missing"})
                continue
        profile = "unverified" if (home / "wrong-profile").exists() else "bean"
        roots = [] if method == "thread/start" else [os.getcwd()]
        if (home / "wrong-roots").exists():
            roots.append(str(home.parent))
        emit(id=wire["id"], result={
            "thread": {"id": thread}, "model": "fixture-model", "modelProvider": "bean_project",
            "cwd": os.getcwd(), "approvalPolicy": "never", "runtimeWorkspaceRoots": roots,
            "activePermissionProfile": {"id": profile}})
    if method == "turn/start":
        assert p["threadId"] == thread and p["permissions"] == "bean"
        assert p["approvalPolicy"] == "never" and p["environments"] == []
        completed = True
        emit(id=wire["id"], result={"turn": {"id": "fixture-turn"}})
        emit(method="item/agentMessage/delta", params={"threadId": thread, "turnId": "fixture-turn",
             "itemId": "answer", "delta": "ok"})
        emit(method="item/completed", params={"threadId": thread, "turnId": "fixture-turn",
             "item": {"type": "agentMessage", "text": "ok"}})
        emit(method="turn/completed", params={"threadId": thread,
             "turn": {"id": "fixture-turn", "status": "completed"}})
if completed:
    remembered.write_text(thread)
`
	wrapper := fmt.Sprintf("#!%s\nfrom pathlib import Path\nTRACE = Path(%q)\nKEY = %q\n%s", python, log, syntheticProjectKey, script)
	if err := os.WriteFile(cli, []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}
	return Options{
		Executable: cli, Canary: canary, Instructions: "fixture instructions",
		Role: "discussion", Model: "fixture-model", Thread: &ThreadState{Dir: filepath.Join(root, "native")},
	}, log
}

type nativeWireCall struct {
	Method string
	Bytes  int
	Params struct {
		Input []struct{ Text string }
	}
}

func readNativeWire(t *testing.T, log string) []nativeWireCall {
	t.Helper()
	f, err := os.Open(log)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var calls []nativeWireCall
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		if strings.Contains(lines.Text(), syntheticProjectKey) {
			t.Fatal("project credential in the request trace")
		}
		var call nativeWireCall
		if err := json.Unmarshal(lines.Bytes(), &call); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, call)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return calls
}

func TestPersistentThreadReopensAndSendsOnlyTheCurrentInput(t *testing.T) {
	o, log := nativeThreadFixture(t)
	ctx := t.Context()
	text := []string{"你好", "上一条的追问", "项目知识更新"}
	var firstDelta []time.Duration
	for n, input := range text {
		s, err := Open(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			o.Thread.ResumeID = s.ID
			if other, err := Open(ctx, o); err == nil {
				other.Close()
				s.Close()
				t.Fatal("second App Server obtained the same native Home")
			}
		}
		start := time.Now()
		answer, err := s.TurnWithUpdates(ctx, input, nil, func(got TurnUpdate) {
			if got.Delta != "" {
				firstDelta = append(firstDelta, time.Since(start))
			}
		})
		s.Close()
		if err != nil || answer != "ok" || s.ID != o.Thread.ResumeID {
			t.Fatalf("turn %d: %q, %v", n+1, answer, err)
		}
	}
	var methods, inputs []string
	var sizes, textSizes []int
	for _, call := range readNativeWire(t, log) {
		methods = append(methods, call.Method)
		if call.Method == "turn/start" && len(call.Params.Input) == 1 {
			inputs = append(inputs, call.Params.Input[0].Text)
			sizes = append(sizes, call.Bytes)
			textSizes = append(textSizes, len(call.Params.Input[0].Text))
		}
	}
	want := []string{
		"initialize", "initialized", "thread/start", "turn/start",
		"initialize", "initialized", "thread/resume", "turn/start",
		"initialize", "initialized", "thread/resume", "turn/start",
	}
	if !reflect.DeepEqual(methods, want) || !reflect.DeepEqual(inputs, text) || len(firstDelta) != len(text) {
		t.Fatalf("wire methods %v, current messages %v, first deltas %v", methods, inputs, firstDelta)
	}
	t.Logf("fixed protocol only: launches=3 thread_starts=1 resumes=2 turn_wire_bytes=%v text_bytes=%v first_delta=%v",
		sizes, textSizes, firstDelta)
}

func TestPersistentThreadFailsClosedOnMissingOrUnverifiedState(t *testing.T) {
	o, log := nativeThreadFixture(t)
	ctx := t.Context()
	o.Thread.ResumeID = "missing"
	if _, err := Open(ctx, o); !errors.Is(err, ErrResumeThread) {
		t.Fatalf("missing home: %v", err)
	}
	if _, err := os.Lstat(o.Thread.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("resume created an empty home")
	}
	o.Thread.ResumeID = ""
	s, err := Open(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Turn(ctx, "seed", nil)
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	o.Thread.ResumeID = "missing"
	if _, err := Open(ctx, o); !errors.Is(err, ErrResumeThread) {
		t.Fatalf("missing thread: %v", err)
	}
	o.Thread.ResumeID = s.ID
	if err := os.WriteFile(filepath.Join(o.Thread.Dir, "wrong-profile"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, o); !errors.Is(err, ErrResumeThread) {
		t.Fatalf("unverified permissions: %v", err)
	}
	if err := os.Remove(filepath.Join(o.Thread.Dir, "wrong-profile")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(o.Thread.Dir, "wrong-roots"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, o); !errors.Is(err, ErrResumeThread) {
		t.Fatalf("expanded workspace root set: %v", err)
	}
	var starts, resumes, turns int
	for _, call := range readNativeWire(t, log) {
		switch call.Method {
		case "thread/start":
			starts++
		case "thread/resume":
			resumes++
		case "turn/start":
			turns++
		}
	}
	if starts != 1 || resumes != 3 || turns != 1 {
		t.Fatalf("unexpected retry or fallback: starts=%d resumes=%d turns=%d", starts, resumes, turns)
	}

	o.Thread = &ThreadState{Dir: os.Getenv("CODEX_HOME")}
	if _, err := Open(ctx, o); err == nil || !strings.Contains(err.Error(), "not a BeanAgent") {
		t.Fatalf("adopted an operator login: %v", err)
	}
	t.Setenv("OPENAI_API_KEY", "")
	if _, err := Open(ctx, o); err == nil || !strings.Contains(err.Error(), "require the project OPENAI_API_KEY") {
		t.Fatalf("project key required: %v", err)
	}
}

func TestPersistentThreadRequiresProtectedParents(t *testing.T) {
	root := nativeFixtureDirectory(t)
	shared := filepath.Join(root, "shared")
	parent := filepath.Join(shared, "private")
	if err := os.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0777); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "native")
	if unlock, err := lockNativeHome(path, true); err == nil {
		unlock()
		t.Fatal("native Home accepted an unprotected ancestor")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory was created before its parent was verified: %v", err)
	}
}

func TestPersistentThreadDeniesUnexpectedToolCalls(t *testing.T) {
	var sent bytes.Buffer
	s := &Session{ID: "thread", Dir: t.TempDir(), nativeThread: true,
		enc: json.NewEncoder(&sent), rx: make(chan packet, 4)}
	s.rx <- packet{ID: json.RawMessage("1"), Result: json.RawMessage(`{"turn":{"id":"turn"}}`)}
	s.rx <- packet{Method: "item/tool/call", ID: json.RawMessage("2"),
		Params: json.RawMessage(`{"threadId":"thread","turnId":"turn","tool":"fixture","arguments":{}}`)}
	s.rx <- packet{Method: "turn/completed",
		Params: json.RawMessage(`{"threadId":"thread","turn":{"id":"turn","status":"completed"}}`)}
	close(s.rx)
	if _, err := s.Turn(t.Context(), "fixture", func(context.Context, string, json.RawMessage) (any, error) {
		t.Fatal("persistent discussion invoked a tool handler")
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&sent)
	var request packet
	if err := decoder.Decode(&request); err != nil {
		t.Fatal(err)
	}
	var denied struct {
		ID     int
		Result struct{ Success *bool }
	}
	if err := decoder.Decode(&denied); err != nil || denied.ID != 2 || denied.Result.Success == nil || *denied.Result.Success {
		t.Fatalf("tool call was not denied: %+v, %v", denied, err)
	}
}

// Opt in from a network-disabled test environment. This seeds one synthetic
// history item locally and does not ask the provider to generate a response.
func TestPersistentThreadInstalledAppServer(t *testing.T) {
	if os.Getenv("BEAN_TEST_CODEX_OFFLINE") != "1" {
		t.Skip("opt in with BEAN_TEST_CODEX_OFFLINE=1 and an installed Codex App Server")
	}
	root := nativeFixtureDirectory(t)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "unused-operator-home"))
	t.Setenv("OPENAI_API_KEY", syntheticProjectKey)
	canary := filepath.Join(root, "unselected")
	if err := os.WriteFile(canary, []byte("outside model scope"), 0600); err != nil {
		t.Fatal(err)
	}
	o := Options{
		Role: "discussion", Canary: canary, Model: "gpt-5", Instructions: "Synthetic local fixture.",
		Thread: &ThreadState{Dir: filepath.Join(root, "native")},
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	first, err := Open(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	o.Thread.ResumeID = first.ID
	_, err = first.call(ctx, "thread/inject_items", map[string]any{
		"threadId": first.ID,
		"items": []any{map[string]any{"type": "message", "role": "user",
			"content": []any{map[string]string{"type": "input_text", "text": "Synthetic local history fixture."}}}},
	})
	first.Close()
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if second.ID != first.ID || second.Dir == first.Dir {
		t.Fatal("the second App Server did not recover the same thread in new scratch space")
	}
	t.Logf("installed %s: same thread restored across two processes; no turn/start", second.Version)
}
