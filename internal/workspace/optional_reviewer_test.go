package workspace

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOptionalReviewerValidationAndAgentManagement(t *testing.T) {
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

	// Non-empty reviewer that does not exist must still be rejected.
	badCfg := Config{
		Main:     "lead",
		Reviewer: "missing",
		Agents:   map[string]Agent{"lead": {Kind: "command", Command: "/bin/true"}},
		Checks:   map[string]Check{"unit": {Argv: []string{"/bin/true"}}},
	}
	if err := badCfg.validate(); err == nil {
		t.Fatal("accepted non-empty unknown reviewer")
	}

	// Omitting reviewer is allowed.
	store, err := initStore(ctx, repo, filepath.Join(root, "state"), Config{
		Main: "lead",
		Agents: map[string]Agent{
			"lead":      {Kind: "command", Command: "/bin/true"},
			"codebuddy": {Kind: "command", Command: "/bin/true"},
			"audit":     {Kind: "command", Command: "/bin/true"},
		},
		Checks: map[string]Check{"unit": {Argv: []string{"/bin/true"}}},
	})
	if err != nil {
		t.Fatalf("init without reviewer failed: %v", err)
	}

	var stdout, diagnostics bytes.Buffer
	runCmd := func(args ...string) (string, error) {
		t.Helper()
		stdout.Reset()
		diagnostics.Reset()
		err := Command(append([]string{"--state", store.Dir}, args...), nil, &stdout, &diagnostics)
		return stdout.String(), err
	}

	// Switching to unknown reviewer fails.
	if _, err := runCmd("use-reviewer", "ghost"); err == nil {
		t.Fatal("accepted unknown reviewer in use-reviewer")
	}
	// Switching to existing agent succeeds.
	if _, err := runCmd("use-reviewer", "audit"); err != nil {
		t.Fatalf("use-reviewer audit failed: %v", err)
	}
	// Removing current main, current reviewer, or unknown agent fails.
	for _, name := range []string{"lead", "audit", "ghost"} {
		if _, err := runCmd("remove-agent", name); err == nil {
			t.Fatalf("remove-agent %q unexpectedly succeeded", name)
		}
	}
	// Disable reviewer, then remove audit.
	if _, err := runCmd("use-reviewer", "--none"); err != nil {
		t.Fatalf("use-reviewer --none failed: %v", err)
	}
	if _, err := runCmd("remove-agent", "audit"); err != nil {
		t.Fatalf("remove-agent audit after --none failed: %v", err)
	}
	state, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	if state.Config.Reviewer != "" {
		t.Fatalf("expected empty reviewer, got %q", state.Config.Reviewer)
	}
	if _, exists := state.Config.Agents["audit"]; exists {
		t.Fatal("audit agent still present after removal")
	}
	if _, exists := state.Config.Agents["codebuddy"]; !exists {
		t.Fatal("codebuddy agent unexpectedly removed")
	}
}

func TestWorkspaceRunWithoutReviewer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("workspace sandbox execution test requires Linux")
	}
	ctx := t.Context()
	root := t.TempDir()
	bwrap := os.Getenv("BEAN_TEST_WORKSPACE_BWRAP")
	if bwrap == "" {
		if path, err := exec.LookPath("bwrap"); err == nil {
			bwrap = path
		}
	}
	if bwrap == "" {
		// Fixture launcher when bubblewrap is not installed in the test environment.
		// Parses "--ro-bind <worktree> /work" and executes the command after "--".
		bwrap = filepath.Join(root, "fixture-sandbox.sh")
		launcher := `#!/bin/sh
set -eu
workdir=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --ro-bind)
      if [ "$3" = "/work" ]; then
        workdir="$2"
      fi
      shift 3
      ;;
    --)
      shift
      break
      ;;
    *)
      shift
      ;;
  esac
done
if [ "$#" -eq 3 ] && [ "$1" = "/bin/sh" ] && [ "$2" = "-c" ] && [ "$3" = "test -d /work && test -c /work/.git" ]; then
  exit 0
fi
if [ -n "$workdir" ]; then
  cd "$workdir"
fi
exec "$@"
`
		if err := os.WriteFile(bwrap, []byte(launcher), 0700); err != nil {
			t.Fatal(err)
		}
	}
	repo := filepath.Join(root, "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("hello\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "base.txt"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Fixture base"},
	} {
		if _, err := git(ctx, repo, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	base, err := head(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}

	// Fixture command adapter: fails loudly if any review role is ever invoked.
	adapter := filepath.Join(root, "fixture-agent.sh")
	script := `#!/bin/sh
set -eu
input="$(cat)"
case "$input" in
  *'"role":"review"'*)
    echo "unexpected review call" >&2
    exit 42
    ;;
  *'"role":"development"'*)
    case "$input" in
      *'"id":"step-a"'*)
        cat <<'EOF'
{"session":"dev-a-1","text":"{\"changes\":[{\"path\":\"a.txt\",\"content\":\"from-a\\n\"}]}"}
EOF
        ;;
      *'"id":"step-b"'*)
        case "$input" in
          *from-a*) ;;
          *) echo "missing upstream a.txt content" >&2; exit 45 ;;
        esac
        cat <<'EOF'
{"session":"dev-b-1","text":"{\"changes\":[{\"path\":\"b.txt\",\"content\":\"from-b\\n\"}]}"}
EOF
        ;;
      *)
        exit 43
        ;;
    esac
    ;;
  *'"role":"summary"'*)
    cat <<'EOF'
{"session":"main-sum-1","text":"Delivery ready without automatic review."}
EOF
    ;;
  *)
    exit 44
    ;;
esac
`
	if err := os.WriteFile(adapter, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	store, err := initStore(ctx, repo, filepath.Join(root, "state"), Config{
		Main:        "antigravity",
		Sandbox:     bwrap,
		Parallelism: 2,
		Revisions:   2,
		Agents: map[string]Agent{
			"antigravity": {Kind: "command", Command: adapter},
			"codebuddy":   {Kind: "command", Command: adapter},
		},
		Checks: map[string]Check{
			"verify": {Argv: []string{"/bin/sh", "-c", "test -f base.txt"}},
		},
	})
	if err != nil {
		t.Fatalf("initStore failed: %v", err)
	}

	state, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	issue, err := store.putPlan(&state, base, Proposal{
		Goal: "Deliver two dependent tasks without a review Agent",
		Tickets: []Ticket{
			{ID: "step-a", Title: "Step A", Brief: "Write a.txt", Agent: "codebuddy", Write: []string{"a.txt"}, Checks: []string{"verify"}},
			{ID: "step-b", Title: "Step B", Brief: "Write b.txt", Agent: "codebuddy", Depends: []string{"step-a"}, Read: []string{"a.txt"}, Write: []string{"b.txt"}, Checks: []string{"verify"}},
		},
	}, "main-plan-1")
	if err != nil {
		t.Fatalf("putPlan failed: %v", err)
	}
	if err := store.approve(ctx, issue.Digest); err != nil {
		t.Fatalf("approve failed: %v", err)
	}
	if err := store.run(ctx, true); err != nil {
		t.Fatalf("run without reviewer failed: %v", err)
	}

	after, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	got := after.Issues[0]
	if got.Phase != "awaiting_acceptance" {
		t.Fatalf("expected issue phase awaiting_acceptance, got %q (reason=%q runs=%+v)", got.Phase, got.Reason, got.Runs)
	}
	if got.Final == "" || got.Summary == "" {
		t.Fatalf("expected final digest and summary, got final=%q summary=%q", got.Final, got.Summary)
	}
	for _, id := range []string{"step-a", "step-b"} {
		run := got.Runs[id]
		if run.Status != "ready" || len(run.Attempts) != 1 {
			t.Fatalf("task %s unexpected run state: %+v", id, run)
		}
		if run.Attempts[0].Review != nil {
			t.Fatalf("task %s should not have a review artifact when reviewer is unset", id)
		}
	}
	if err := store.accept(got.Number, got.Final); err != nil {
		t.Fatalf("accept failed: %v", err)
	}

	// Verify config JSON omits empty reviewer.
	rawCfg, err := json.Marshal(after.Config)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCfg), `"reviewer"`) {
		t.Fatalf("expected empty reviewer to be omitted from JSON: %s", rawCfg)
	}
}

func TestRetryWithoutReviewerMarksReady(t *testing.T) {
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
	base, err := head(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	store, err := initStore(ctx, repo, filepath.Join(root, "state"), Config{
		Main:   "lead",
		Agents: map[string]Agent{"lead": {Kind: "command", Command: "/bin/true"}},
		Checks: map[string]Check{"ok": {Argv: []string{"/bin/true"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	issue, err := store.putPlan(&state, base, Proposal{
		Goal:    "Retry candidate without reviewer",
		Tickets: []Ticket{{ID: "t1", Title: "T1", Brief: "Write file", Agent: "lead", Write: []string{"x.txt"}}},
	}, "plan-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.approve(ctx, issue.Digest); err != nil {
		t.Fatal(err)
	}
	content := "ok\n"
	cand := Candidate{
		Plan:    issue.Digest,
		Ticket:  "t1",
		Attempt: 1,
		Session: "worker-1",
		Changes: []Change{{Path: "x.txt", Content: &content}},
		Tests:   []TestResult{{Name: "ok", Exit: 0}},
	}
	if err := store.saveArtifact(issue.Number, "t1", 1, "candidate", cand); err != nil {
		t.Fatal(err)
	}
	candDigest := digest(cand)
	if err := store.update(func(st *State) error {
		cur := &st.Issues[0]
		cur.Runs["t1"] = Run{
			Status: "needs_check",
			Reason: "interrupted",
			Attempts: []Attempt{{
				Number:    1,
				Worker:    "worker-1",
				Candidate: candDigest,
			}},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.retry("t1", "verified candidate artifact"); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	after, err := store.read()
	if err != nil {
		t.Fatal(err)
	}
	if got := after.Issues[0].Runs["t1"].Status; got != "ready" {
		t.Fatalf("expected status ready after retry without reviewer, got %q", got)
	}
}
