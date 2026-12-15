package workspace

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupApplyFixture(t *testing.T, accepted bool) (Store, string, string, string) {
	t.Helper()
	repo := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, err := gitWithDetails(t.Context(), repo, nil, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "--template=", "-q")
	run("config", "user.name", "Fixture")
	run("config", "user.email", "fixture@example.invalid")
	greeting := filepath.Join(repo, "greeting.txt")
	if err := os.WriteFile(greeting, []byte("hello old\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("add", "greeting.txt")
	run("commit", "-m", "initial")
	base := run("rev-parse", "HEAD")

	patch := []byte(strings.Join([]string{
		"diff --git a/greeting.txt b/greeting.txt",
		"--- a/greeting.txt",
		"+++ b/greeting.txt",
		"@@ -1 +1 @@",
		"-hello old",
		"+hello applied",
		"",
	}, "\n"))

	stateDir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	store := Store{Dir: stateDir}
	plan := Plan{
		Proposal: Proposal{
			Goal: "Update greeting",
			Tickets: []Ticket{
				{ID: "t1", Title: "Update", Brief: "Update greeting", Agent: "builder", Write: []string{"greeting.txt"}},
			},
		},
		Base: base,
	}
	planDigest := digest(plan)
	cand := Candidate{
		Plan:    planDigest,
		Ticket:  "integration",
		Attempt: 1,
		Patch:   patch,
		Tests:   []TestResult{{Name: "test", Exit: 0}},
	}
	candDigest := digest(cand)
	candPath := store.artifactPath(1, "integration", 1, "candidate")
	if err := os.MkdirAll(filepath.Dir(candPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := atomicJSON(filepath.Dir(candPath), candPath, cand); err != nil {
		t.Fatal(err)
	}

	phase := "awaiting_acceptance"
	if accepted {
		phase = "accepted"
	}
	st := State{
		Version:    1,
		Repository: repo,
		Config:     Config{Main: "codex"},
		Issues: []Issue{
			{
				Number:   1,
				Phase:    phase,
				Approved: true,
				Accepted: accepted,
				Digest:   planDigest,
				Plan:     plan,
				Final:    candDigest,
			},
		},
	}
	if err := atomicJSON(stateDir, store.statePath(), st); err != nil {
		t.Fatal(err)
	}
	return store, repo, base, candDigest
}

func TestApplyAcceptedPatchWorktreeBranchAndRejections(t *testing.T) {
	// 1. Unaccepted delivery must be rejected without touching the worktree.
	unacceptedStore, unacceptedRepo, _, _ := setupApplyFixture(t, false)
	if _, err := unacceptedStore.ApplyAcceptedPatch(t.Context(), 1, "", ""); err == nil || !strings.Contains(err.Error(), "not accepted") {
		t.Fatalf("expected unaccepted delivery rejection, got %v", err)
	}
	var outBuf, errBuf bytes.Buffer
	if err := Command([]string{"--state", unacceptedStore.Dir, "apply", "1"}, nil, &outBuf, &errBuf); err == nil || !strings.Contains(err.Error(), "not accepted") {
		t.Fatalf("expected CLI apply rejection for unaccepted delivery, got %v", err)
	}
	gotBytes, err := os.ReadFile(filepath.Join(unacceptedRepo, "greeting.txt"))
	if err != nil || string(gotBytes) != "hello old\n" {
		t.Fatalf("unaccepted apply modified worktree: %q err=%v", gotBytes, err)
	}

	// 2. Accepted delivery: check & apply to current worktree.
	store, repo, base, candDigest := setupApplyFixture(t, true)
	origBranch := gitCurrentBranch(t.Context(), repo)

	// 2a. Conflicting uncommitted edit in worktree must fail --check and keep user's bytes intact.
	userEdit := "user hand edit\n"
	if err := os.WriteFile(filepath.Join(repo, "greeting.txt"), []byte(userEdit), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyAcceptedPatch(t.Context(), 1, candDigest, ""); err == nil || !strings.Contains(err.Error(), "bean workspace patch 1") {
		t.Fatalf("expected conflict rejection with manual patch hint, got %v", err)
	}
	gotBytes, err = os.ReadFile(filepath.Join(repo, "greeting.txt"))
	if err != nil || string(gotBytes) != userEdit {
		t.Fatalf("conflicting apply altered user edit: got %q want %q", gotBytes, userEdit)
	}

	// 2b. Invalid, empty (--branch ""), or already-existing branch names must be rejected without switching branches.
	if err := os.WriteFile(filepath.Join(repo, "greeting.txt"), []byte("hello old\n"), 0644); err != nil {
		t.Fatal(err)
	}
	outBuf.Reset()
	errBuf.Reset()
	if err := Command([]string{"--state", store.Dir, "apply", "1", "--branch", ""}, nil, &outBuf, &errBuf); err == nil {
		t.Fatal("expected CLI apply --branch '' to be rejected")
	}
	if got, err := os.ReadFile(filepath.Join(repo, "greeting.txt")); err != nil || string(got) != "hello old\n" {
		t.Fatalf("empty --branch modified worktree: %q err=%v", got, err)
	}
	for _, badBranch := range []string{"-bad", "bad..name", "bad branch", origBranch} {
		if _, err := store.ApplyAcceptedPatch(t.Context(), 1, candDigest, badBranch); err == nil {
			t.Fatalf("expected branch %q to be rejected", badBranch)
		}
		if cur := gitCurrentBranch(t.Context(), repo); cur != origBranch {
			t.Fatalf("failed branch apply switched branch to %q", cur)
		}
	}

	// Verify apply confirmation screen blocks 'y' when terminal is too small to display full digest.
	act := deskApplyAction{issue: 1, digest: candDigest, files: []string{"greeting.txt"}, confirming: true}
	if screen, key := act.confirmationScreen(80, 3, ""); key != 0 || !strings.Contains(screen, "Resize to confirm") {
		t.Fatalf("expected small terminal to disable confirm key, got key=%q screen=%q", key, screen)
	}
	if _, key := act.confirmationScreen(80, 24, ""); key != 'y' {
		t.Fatalf("expected 80x24 terminal to allow 'y' confirm key, got %q", key)
	}

	// 2c. Apply to current worktree succeeds, updates file bytes, and does not auto-commit.
	res, err := store.ApplyAcceptedPatch(t.Context(), 1, candDigest, "")
	if err != nil {
		t.Fatalf("apply to current worktree failed: %v", err)
	}
	if res.Issue != 1 || res.Digest != candDigest || res.Created || res.FileCount != 1 || len(res.Files) != 1 || res.Files[0] != "greeting.txt" {
		t.Fatalf("unexpected apply result: %+v", res)
	}
	gotBytes, err = os.ReadFile(filepath.Join(repo, "greeting.txt"))
	if err != nil || string(gotBytes) != "hello applied\n" {
		t.Fatalf("expected applied bytes, got %q err=%v", gotBytes, err)
	}
	if curHead, err := head(t.Context(), repo); err != nil || curHead != base {
		t.Fatalf("apply must not auto-commit: head=%q base=%q err=%v", curHead, base, err)
	}

	// 3. CLI apply --branch creates new branch, applies patch, and leaves original branch clean.
	store2, repo2, _, candDigest2 := setupApplyFixture(t, true)
	origBranch2 := gitCurrentBranch(t.Context(), repo2)
	outBuf.Reset()
	errBuf.Reset()
	if err := Command([]string{"--state", store2.Dir, "apply", "1", "--branch", "bean/issue-1"}, nil, &outBuf, &errBuf); err != nil {
		t.Fatalf("CLI apply --branch failed: %v (stderr=%q)", err, errBuf.String())
	}
	var cliRes ApplyResult
	if err := json.Unmarshal(outBuf.Bytes(), &cliRes); err != nil {
		t.Fatalf("decode CLI apply JSON: %v (%q)", err, outBuf.String())
	}
	if !cliRes.Created || cliRes.Branch != "bean/issue-1" || cliRes.Digest != candDigest2 || cliRes.FileCount != 1 {
		t.Fatalf("unexpected CLI apply result: %+v", cliRes)
	}
	if cur := gitCurrentBranch(t.Context(), repo2); cur != "bean/issue-1" {
		t.Fatalf("expected current branch bean/issue-1, got %q", cur)
	}
	gotBytes, err = os.ReadFile(filepath.Join(repo2, "greeting.txt"))
	if err != nil || string(gotBytes) != "hello applied\n" {
		t.Fatalf("expected applied bytes on new branch, got %q err=%v", gotBytes, err)
	}
	// Original branch committed content remains untouched.
	origContent, err := committed(t.Context(), repo2, origBranch2, "greeting.txt")
	if err != nil || origContent != "hello old\n" {
		t.Fatalf("original branch content changed: %q err=%v", origContent, err)
	}
}
