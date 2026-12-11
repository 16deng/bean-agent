package workspace

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/adapter/codex"
)

func TestCommandHarnessNDJSONStreamsIncrementally(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("shell test fixture requires Linux or macOS")
	}
	ctx := t.Context()
	root := t.TempDir()
	gate := filepath.Join(root, "continue.gate")
	script := filepath.Join(root, "stream-adapter")
	body := `#!/bin/sh
set -eu
cat >/dev/null
printf '{"type":"status","tool":"search","status":"running"}\n'
printf '{"type":"delta","delta":"part1 "}\n'
n=0
while [ ! -f "$1" ]; do
  n=$((n + 1))
  if [ "$n" -gt 200 ]; then
    exit 9
  fi
  sleep 0.01
done
printf '\n'
printf '{"type":"delta","item_id":"msg-2","delta":"part2"}\n'
printf '{"type":"final","session":"ndjson-session-1","text":"part1 part2"}\n'
`
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}

	profile := Agent{
		Kind:     "command",
		Command:  script,
		Args:     []string{gate},
		Protocol: "ndjson",
	}
	var got []codex.TurnUpdate
	answer, err := callAgentWithUpdates(ctx, profile, request{Role: "discussion"}, func(u codex.TurnUpdate) {
		got = append(got, u)
		if u.Delta == "part1 " {
			if writeErr := os.WriteFile(gate, []byte("go"), 0600); writeErr != nil {
				t.Errorf("write gate: %v", writeErr)
			}
		}
	})
	if err != nil {
		t.Fatalf("callAgentWithUpdates: %v", err)
	}
	if answer.Session != "ndjson-session-1" || answer.Text != "part1 part2" {
		t.Fatalf("unexpected reply: %+v", answer)
	}
	want := []codex.TurnUpdate{
		{Tool: "search", Status: "running"},
		{ItemID: "reply", Delta: "part1 "},
		{ItemID: "msg-2", Delta: "part2"},
		{TurnDone: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("updates mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}

	// Non-streaming callers (observe == nil) also succeed with the final reply.
	answer, err = callAgent(ctx, profile, request{Role: "development"})
	if err != nil {
		t.Fatalf("callAgent without observer: %v", err)
	}
	if answer.Session != "ndjson-session-1" || answer.Text != "part1 part2" {
		t.Fatalf("unexpected non-streaming reply: %+v", answer)
	}
}

func TestCommandHarnessNDJSONRejectsProtocolErrors(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("shell test fixture requires Linux or macOS")
	}
	ctx := t.Context()
	root := t.TempDir()

	cases := []struct {
		name   string
		script string
		want   string
	}{
		{
			name:   "missing final",
			script: "printf '{\"type\":\"delta\",\"delta\":\"hi\"}\\n'\n",
			want:   "final NDJSON event",
		},
		{
			name:   "duplicate final",
			script: "printf '{\"type\":\"final\",\"session\":\"s1\",\"text\":\"a\"}\\n{\"type\":\"final\",\"session\":\"s1\",\"text\":\"b\"}\\n'\n",
			want:   "after final",
		},
		{
			name:   "event after final",
			script: "printf '{\"type\":\"final\",\"session\":\"s1\",\"text\":\"a\"}\\n{\"type\":\"delta\",\"delta\":\"late\"}\\n'\n",
			want:   "after final",
		},
		{
			name:   "empty final session",
			script: "printf '{\"type\":\"final\",\"session\":\"\",\"text\":\"a\"}\\n'\n",
			want:   "invalid final event",
		},
		{
			name:   "invalid json line",
			script: "printf 'not-json\\n'\n",
			want:   "invalid NDJSON event",
		},
		{
			name:   "unknown event type",
			script: "printf '{\"type\":\"ping\"}\\n'\n",
			want:   "unknown NDJSON event type",
		},
		{
			name:   "unknown field",
			script: "printf '{\"type\":\"delta\",\"delta\":\"hi\",\"extra\":1}\\n'\n",
			want:   "invalid NDJSON event",
		},
		{
			name:   "invalid fields on delta",
			script: "printf '{\"type\":\"delta\",\"delta\":\"hi\",\"session\":\"s1\"}\\n'\n",
			want:   "invalid fields on delta",
		},
		{
			name:   "status without tool",
			script: "printf '{\"type\":\"status\",\"status\":\"running\"}\\n'\n",
			want:   "invalid fields on status",
		},
		{
			name:   "nonzero exit after final",
			script: "printf '{\"type\":\"final\",\"session\":\"s1\",\"text\":\"ok\"}\\n'\nexit 3\n",
			want:   "exit status 3",
		},
		{
			name:   "exceeds response budget",
			script: "dd if=/dev/zero bs=1024 count=2100 2>/dev/null | tr '\\0' 'a'\n",
			want:   "exceeds 2 MiB",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scriptPath := filepath.Join(root, strings.ReplaceAll(tc.name, " ", "_"))
			content := "#!/bin/sh\nset -eu\ncat >/dev/null\n" + tc.script
			if err := os.WriteFile(scriptPath, []byte(content), 0700); err != nil {
				t.Fatal(err)
			}
			var sawDone bool
			_, err := callAgentWithUpdates(ctx, Agent{
				Kind:     "command",
				Command:  scriptPath,
				Protocol: "ndjson",
			}, request{Role: "discussion"}, func(u codex.TurnUpdate) {
				if u.TurnDone {
					sawDone = true
				}
			})
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.want)
			}
			if sawDone {
				t.Fatal("TurnDone must not be emitted on failure")
			}
		})
	}
}

func TestCommandHarnessJSONProtocolRemainsCompatible(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("shell test fixture requires Linux or macOS")
	}
	ctx := t.Context()
	root := t.TempDir()
	script := filepath.Join(root, "json-adapter")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat >/dev/null\nprintf '{\"session\":\"s-json\",\"text\":\"hello\"}\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, proto := range []string{"", "json"} {
		answer, err := callAgent(ctx, Agent{Kind: "command", Command: script, Protocol: proto}, request{Role: "discussion"})
		if err != nil || answer.Session != "s-json" || answer.Text != "hello" {
			t.Fatalf("protocol %q failed: reply=%+v err=%v", proto, answer, err)
		}
	}
}

func TestDiscussionStreamsWithNDJSONCommandMainAgent(t *testing.T) {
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
	script := filepath.Join(root, "main-ndjson")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
set -eu
case "$(cat)" in *'"role":"discussion"'*) ;; *) exit 7 ;; esac
printf '{"type":"status","tool":"antigravity","status":"thinking"}\n'
printf '{"type":"delta","delta":"hello "}\n'
printf '{"type":"delta","delta":"world"}\n'
printf '{"type":"final","session":"main-ndjson-1","text":"hello world"}\n'
`), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := initStore(ctx, repo, filepath.Join(root, "state"), Config{
		Main:     "lead",
		Reviewer: "lead",
		Agents: map[string]Agent{
			"lead": {Kind: "command", Command: script, Protocol: "ndjson"},
		},
		Checks: map[string]Check{"check": {Argv: []string{"/bin/true"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var updates []codex.TurnUpdate
	var received bool
	_, err = store.discussMessageWithUpdates(ctx, "hi", false, "msg-1", func() { received = true }, func(u codex.TurnUpdate) {
		updates = append(updates, u)
	})
	if err != nil {
		t.Fatalf("discussMessageWithUpdates: %v", err)
	}
	if !received {
		t.Fatal("received callback was not called")
	}
	wantUpdates := []codex.TurnUpdate{
		{Tool: "antigravity", Status: "thinking"},
		{ItemID: "reply", Delta: "hello "},
		{ItemID: "reply", Delta: "world"},
		{TurnDone: true},
	}
	if !reflect.DeepEqual(updates, wantUpdates) {
		t.Fatalf("updates = %#v, want %#v", updates, wantUpdates)
	}
	state, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Discussion) != 2 || state.Discussion[1].Session != "main-ndjson-1" || state.Discussion[1].Text != "hello world" {
		t.Fatalf("unexpected persisted discussion: %+v", state.Discussion)
	}
}

