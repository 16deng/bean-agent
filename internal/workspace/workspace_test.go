package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

const (
	renameSource = "legacy.sh"
	renameTarget = "scripts/maintain.sh"
	renameText   = "#!/bin/sh\n# 保留原字节\nprintf 'ok\\n'"
)

func TestPlanRejectsScopeOverlapAndCycles(t *testing.T) {
	cfg := Config{Agents: map[string]Agent{"developer": {}}, Checks: map[string]Check{"test": {}}}
	one := Ticket{ID: "one", Title: "One", Brief: "Change a file", Agent: "developer", Write: []string{"pkg/main.go"}}
	two := Ticket{ID: "two", Title: "Two", Brief: "Change another file", Agent: "developer", Write: []string{"pkg/main.go"}}
	if err := (Proposal{"Goal", []Ticket{one, two}}).validate(cfg); err == nil {
		t.Fatal("overlapping write grants accepted")
	}
	two.Write = []string{"pkg/another.go"}
	one.Depends, two.Depends = []string{"two"}, []string{"one"}
	if err := (Proposal{"Goal", []Ticket{one, two}}).validate(cfg); err == nil {
		t.Fatal("dependency cycle accepted")
	}
	output := "bad"
	if err := validateChanges([]Change{{Path: "../secret", Content: &output}}, one.Write); err == nil {
		t.Fatal("out-of-scope edit accepted")
	}
}

func TestWorkspaceChangeJSON(t *testing.T) {
	const legacy = `{"plan":"old","ticket":"files","attempt":1,"changes":[{"path":"gone.txt","content":null},{"path":"empty.txt","content":""}],"patch":null,"tests":null}`
	var candidate Candidate
	if err := decode([]byte(legacy), &candidate); err != nil || digest(candidate) != domain.Hash([]byte(legacy)) {
		t.Fatalf("legacy candidate digest changed: %+v %v", candidate, err)
	}
	const renamed = `{"path":"new.txt","rename_from":"old.txt"}`
	var change Change
	if err := decode([]byte(renamed), &change); err != nil || change.Path != "new.txt" || change.RenameFrom != "old.txt" || change.Content != nil {
		t.Fatalf("rename did not decode: %+v %v", change, err)
	}
	got, err := json.Marshal(change)
	if err != nil || string(got) != renamed {
		t.Fatalf("rename encoded as %s: %v", got, err)
	}
	for _, data := range []string{
		`{"path":"new.txt"}`,
		`{"path":"new.txt","rename_from":null}`,
		`{"path":"new.txt","rename_from":""}`,
		`{"path":"new.txt","rename_from":1}`,
		`{"path":"new.txt","rename_from":"old.txt","content":null}`,
		`{"path":"new.txt","rename_from":"old.txt","content":""}`,
	} {
		if err := decode([]byte(data), &change); err == nil {
			t.Errorf("accepted invalid change %s", data)
		}
	}
}

func TestWorkspaceRenameScope(t *testing.T) {
	move := Change{Path: "target.txt", RenameFrom: "source.txt"}
	otherTarget := Change{Path: "other.txt", RenameFrom: "source.txt"}
	otherSource := Change{Path: "target.txt", RenameFrom: "other.txt"}
	edit := "updated"
	for _, tt := range []struct {
		name    string
		changes []Change
		write   []string
	}{
		{"source not granted", []Change{move}, []string{"target.txt"}},
		{"destination not granted", []Change{move}, []string{"source.txt"}},
		{"self rename", []Change{{Path: "source.txt", RenameFrom: "source.txt"}}, []string{"source.txt"}},
		{"duplicate source", []Change{move, otherTarget}, []string{"source.txt", "target.txt", "other.txt"}},
		{"duplicate destination", []Change{move, otherSource}, []string{"source.txt", "target.txt", "other.txt"}},
		{"modify source and rename", []Change{{Path: "source.txt", Content: &edit}, move}, []string{"source.txt", "target.txt"}},
		{"rename and delete destination", []Change{move, {Path: "target.txt"}}, []string{"source.txt", "target.txt"}},
		{"mixed approved and unapproved changes", []Change{{Path: "other.txt", Content: &edit}, move}, []string{"other.txt", "target.txt"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateChanges(tt.changes, tt.write); err == nil {
				t.Fatal("candidate used the same path twice or a path outside the ticket")
			}
		})
	}
}

func TestWorkspaceRenameRejectsInvalidFiles(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("workspace rename isolation uses Linux and Bubblewrap")
	}
	ctx := t.Context()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("folder", 0700); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		"source.txt": "unchanged\n", "occupied.txt": "keep\n", "folder/inside.txt": "untouched\n", "binary.txt": "\xff\x00",
	} {
		if err := root.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for path, target := range map[string]string{"link.txt": "source.txt", "dangling.txt": "missing.txt", "alias": "folder"} {
		if err := root.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}} {
		if _, err := git(ctx, dir, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	status := func() []byte {
		t.Helper()
		data, err := git(ctx, dir, nil, "diff", "--no-ext-diff", "--binary")
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	index, err := git(ctx, dir, nil, "ls-files", "--stage", "-z")
	if err != nil {
		t.Fatal(err)
	}
	tree := &workspaceTree{dir: dir, root: root}
	for _, tt := range []struct{ from, to, want string }{
		{"missing.txt", "new.txt", "rename source"},
		{"folder", "new.txt", "rename source"},
		{"binary.txt", "new.txt", "text input limits"},
		{"link.txt", "new.txt", "rename source"},
		{"alias/inside.txt", "new.txt", "rename source"},
		{"occupied.txt/inside.txt", "new.txt", "rename source"},
		{"source.txt", "occupied.txt", "already exists"},
		{"source.txt", "folder", "rename destination"},
		{"source.txt", "link.txt", "rename destination"},
		{"source.txt", "dangling.txt", "rename destination"},
		{"source.txt", "alias/new.txt", "rename destination"},
		{"source.txt", "occupied.txt/new.txt", "rename destination"},
	} {
		t.Run(tt.from+" -> "+tt.to, func(t *testing.T) {
			err := tree.apply(ctx, []Change{{Path: tt.to, RenameFrom: tt.from}})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("wanted %s refusal, got %v", tt.want, err)
			}
			current, err := git(ctx, dir, nil, "ls-files", "--stage", "-z")
			if err != nil || !bytes.Equal(index, current) || len(status()) != 0 {
				t.Fatalf("rejected rename changed checkout or index: %v", err)
			}
			if files, err := git(ctx, dir, nil, "ls-files", "--others", "--exclude-standard", "-z"); err != nil || len(files) != 0 {
				t.Fatalf("rejected rename created untracked paths %q: %v", files, err)
			}
		})
	}
}

func TestInterruptedAttemptsRecoverOnlyTheirOwnDurableResult(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	i := Issue{Number: 1, Digest: strings.Repeat("a", 64), Approved: true, Phase: "working",
		Plan: Plan{Proposal: Proposal{Tickets: []Ticket{{ID: "saved"}, {ID: "lost"}}}, Config: Config{Reviewer: "reviewer", Parallelism: 2}},
		Runs: map[string]Run{
			"saved": {Status: "running", Attempts: []Attempt{{Number: 1}}},
			"lost":  {Status: "running", Attempts: []Attempt{{Number: 1}}},
		}}
	state := State{Version: 1, Issues: []Issue{i}}
	if err := atomicJSON(s.Dir, s.statePath(), state); err != nil {
		t.Fatal(err)
	}
	c := Candidate{Plan: i.Digest, Ticket: "saved", Attempt: 1, Session: "worker-one", Tests: []TestResult{{Name: "tests", Exit: 0}}}
	if err := s.saveArtifact(1, "saved", 1, "candidate", c); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.recover(); err != nil {
			t.Fatal(err)
		}
	}
	state, err := s.read()
	if err != nil {
		t.Fatal(err)
	}
	runs := state.Issues[0].Runs
	if runs["saved"].Status != "review" || runs["saved"].Attempts[0].Candidate != digest(c) ||
		runs["lost"].Status != "needs_check" || len(runs["lost"].Attempts) != 1 {
		t.Fatalf("incorrect replay or unsafe retry %+v", runs)
	}
	if err = s.retry("lost", "Previous worker has exited."); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.claim(t.Context(), 0)
	if err != nil || len(jobs) != 2 || jobs[1].ticket.ID != "lost" || jobs[1].attempt != 2 {
		t.Fatalf("retry did not reserve a new attempt %+v %v", jobs, err)
	}
	if err = s.record(&jobs[1].issue, "running", "lost", 1, nil); err == nil {
		t.Fatal("old attempt replaced the new attempt")
	}
}

func TestQueuedWorkChecksExecutionProjectBeforeClaiming(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	initRepo := func() {
		t.Helper()
		if err := os.Mkdir(repo, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := git(ctx, repo, nil, "init", "-q"); err != nil {
			t.Fatal(err)
		}
	}
	initRepo()
	canonical, err := repository(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	common, err := commonGitDir(ctx, canonical)
	if err != nil {
		t.Fatal(err)
	}
	id, err := projectID(common, true)
	if err != nil {
		t.Fatal(err)
	}
	s := Store{Dir: t.TempDir()}
	state := State{Version: 1, Repository: canonical, ProjectID: id, Issues: []Issue{{
		Number: 1, Approved: true, Phase: "working",
		Plan: Plan{Proposal: Proposal{Tickets: []Ticket{{ID: "task"}}}, Config: Config{Parallelism: 1}},
		Runs: map[string]Run{"task": {Status: "queued"}},
	}}}
	if err := atomicJSON(s.Dir, s.statePath(), state); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.statePath())
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(root, "old")
	if err := os.Rename(repo, old); err != nil {
		t.Fatal(err)
	}
	initRepo()
	if jobs, err := s.claim(ctx, 0); err == nil || len(jobs) != 0 || !strings.Contains(err.Error(), "different Git repository") {
		t.Fatalf("replacement checkout obtained jobs %+v or unexpected error %v", jobs, err)
	}
	if after, err := os.ReadFile(s.statePath()); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("denied claim changed the private state: %v", err)
	}
	if err := os.Rename(repo, filepath.Join(root, "replacement")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old, repo); err != nil {
		t.Fatal(err)
	}
	if jobs, err := s.claim(ctx, 0); err != nil || len(jobs) != 1 || jobs[0].attempt != 1 {
		t.Fatalf("restored checkout did not get its first attempt: %+v %v", jobs, err)
	}
}

func TestWorkspaceWorkflow(t *testing.T) {
	sandbox := os.Getenv("BEAN_TEST_WORKSPACE_BWRAP")
	if sandbox == "" {
		t.Skip("set BEAN_TEST_WORKSPACE_BWRAP to an installed Linux bubblewrap for the real Git workflow test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	testFile := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	parent := t.TempDir()
	repo := filepath.Join(parent, "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) []byte {
		t.Helper()
		out, err := git(ctx, repo, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	runGit("init", "-q")
	testFile(repo, "alpha.txt", "alpha before\n")
	testFile(repo, "beta.txt", "beta before\n")
	testFile(repo, "old.txt", "deprecated\n")
	testFile(repo, renameSource, renameText)
	if err := os.Chmod(filepath.Join(repo, renameSource), 0700); err != nil {
		t.Fatal(err)
	}
	testFile(repo, "README.md", "Official project description\n")
	testFile(repo, "rules.md", "Alpha acceptance rules\n")
	testFile(repo, "private.txt", "PRIVATE_FIXTURE_NEVER_SENT\n")
	runGit("add", ".")
	runGit("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Initial commit")
	testFile(repo, "beta.txt", "owner uncommitted edit\n")
	testFile(repo, renameSource, "owner staged source edit\n")
	runGit("add", "--", renameSource)
	testFile(repo, renameSource, "owner unstaged source edit\n")
	sourceStatus := runGit("status", "--porcelain=v1", "-z")
	sourceIndex := runGit("ls-files", "--stage", "-z")
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BEAN_MVP_AGENT_FIXTURE", parent)
	fixture := Agent{Kind: "command", Command: program, Args: []string{"-test.run=^TestWorkspaceAgentProcess$"}}
	cfg := Config{
		Main: "main", Reviewer: "reviewer", Sandbox: sandbox, Parallelism: 2,
		Agents: map[string]Agent{"main": fixture, "reviewer": fixture, "dev-one": fixture, "dev-two": fixture},
		Checks: map[string]Check{
			"alpha": {Argv: []string{"/bin/sh", "-c", "test \"$(cat alpha.txt)\" = 'alpha after' && test \"$(cat new.txt)\" = 'new artifact'"}},
			"beta": {Argv: []string{"/bin/sh", "-c", `test "$(cat beta.txt)" = 'beta after' &&
				test ! -e old.txt && test ! -e legacy.sh && test "$(scripts/maintain.sh)" = 'ok'`}},
		},
		Context: []string{"README.md"}, Knowledge: []string{"rules.md"},
	}
	store, err := initStore(ctx, repo, filepath.Join(parent, "state"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.discuss(ctx, "PRIVATE_MAIN_ONLY: clarify the two modules", false); err != nil {
		t.Fatal(err)
	}
	draft, err := store.discuss(ctx, "Draft the two updates and preserve the owner's changes", true)
	if err != nil {
		t.Fatal(err)
	}
	i := draft.(Issue)
	if err = store.run(ctx, true); err != nil {
		t.Fatal(err)
	}
	st, err := store.read()
	if err != nil || len(st.Issues[0].Runs) != 0 {
		t.Fatalf("run before approval: %v %#v", err, st.Issues)
	}
	if store.approve(ctx, strings.Repeat("a", 64)) == nil {
		t.Fatal("wrong plan digest approved")
	}
	if err = store.comment(i.Number, "alpha", "@dev-one Keep the output newline"); err != nil {
		t.Fatal(err)
	}
	if err = store.approve(ctx, i.Digest); err != nil {
		t.Fatal(err)
	}
	if err = store.run(ctx, true); err != nil {
		t.Fatal(err)
	}
	st, err = store.read()
	if err != nil {
		t.Fatal(err)
	}
	i = st.Issues[0]
	alpha, beta := i.Runs["alpha"], i.Runs["beta"]
	if i.Phase != "awaiting_acceptance" || i.Summary != "Two modules delivered and checked." ||
		len(alpha.Attempts) != 2 || len(beta.Attempts) != 1 || alpha.Attempts[0].Review.Verdict != "revise" ||
		alpha.Attempts[1].Review.Verdict != "approve" || alpha.Attempts[0].Candidate == alpha.Attempts[1].Candidate {
		t.Fatalf("unexpected final issue: %+v alpha=%+v beta=%+v", i, alpha, beta)
	}
	workspace := func(args ...string) []byte {
		t.Helper()
		var stdout bytes.Buffer
		if err := Command(append([]string{"--state", store.Dir}, args...), nil, &stdout, io.Discard); err != nil {
			t.Fatalf("workspace %s: %v", args[0], err)
		}
		return stdout.Bytes()
	}
	issueID := strconv.Itoa(i.Number)
	var c Candidate
	if err := decode(workspace("receipt", issueID), &c); err != nil || len(c.Changes) != 5 || len(c.Tests) != 2 || !allPassed(c.Tests) || digest(c) != i.Final {
		t.Fatalf("incorrect final receipt %+v %v", c, err)
	}
	if got := c.Changes[4]; got != (Change{Path: renameTarget, RenameFrom: renameSource}) {
		t.Fatalf("rename endpoints missing in receipt: %+v", got)
	}
	patch := workspace("patch", issueID)
	if !bytes.Equal(patch, c.Patch) {
		t.Fatal("workspace patch does not match the final receipt")
	}
	if err = store.accept(i.Number, alpha.Attempts[0].Candidate); err == nil {
		t.Fatal("old version accepted as final")
	}
	if err = store.accept(i.Number, i.Final); err != nil {
		t.Fatal(err)
	}
	if err = store.run(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err = store.openCandidate(i.Number, "alpha", 1); err != nil {
		t.Fatal("earlier candidate is not reopenable", err)
	}
	state, err := store.read()
	if err != nil || !state.Issues[0].Accepted || len(state.Issues[0].Runs["alpha"].Attempts) != 2 {
		t.Fatal("reopening repeated the run", err)
	}
	checkFile := func(dir, path, expected string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil || string(b) != expected {
			t.Fatalf("%s: expected %q, got %q (%v)", path, expected, b, err)
		}
	}

	checkFile(repo, "beta.txt", "owner uncommitted edit\n")
	checkFile(repo, renameSource, "owner unstaged source edit\n")
	if string(runGit("show", ":"+renameSource)) != "owner staged source edit\n" ||
		!bytes.Equal(sourceStatus, runGit("status", "--porcelain=v1", "-z")) ||
		!bytes.Equal(sourceIndex, runGit("ls-files", "--stage", "-z")) {
		t.Fatal("owner's source status or staged bytes changed")
	}

	clone := filepath.Join(parent, "independent-clone")
	runGit("clone", "--no-local", "-q", "--", repo, clone)
	if base, err := head(ctx, clone); err != nil || base != i.Plan.Base {
		t.Fatalf("clean clone has base %s: %v", base, err)
	}
	if _, err = git(ctx, clone, patch, "apply", "--check", "-"); err != nil {
		t.Fatal("candidate patch cannot replay on its recorded Git base", err)
	}
	if _, err = git(ctx, clone, patch, "apply", "--index", "-"); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{"alpha.txt": "alpha after\n", "beta.txt": "beta after\n", "new.txt": "new artifact\n\n", renameTarget: renameText} {
		checkFile(clone, path, body)
	}
	for _, path := range []string{"old.txt", renameSource} {
		if _, err = os.Lstat(filepath.Join(clone, path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("deleted %s is still present in replay: %v", path, err)
		}
	}
	info, err := os.Stat(filepath.Join(clone, renameTarget))
	if err != nil || info.Mode().Perm()&0100 == 0 {
		t.Fatalf("renamed file lost executable mode: %v", err)
	}
	t.Logf("two concurrent workers, three reviewed candidates, and final receipt %s replayed in a clean clone: %s -> %s, original staged and working bytes preserved", i.Final, renameSource, renameTarget)
}

func TestWorkspaceAgentProcess(t *testing.T) {
	dir := os.Getenv("BEAN_MVP_AGENT_FIXTURE")
	if dir == "" {
		return
	}
	var req request
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		t.Fatal(err)
	}
	answer := reply{Session: fmt.Sprintf("%s-%d-%d", req.Role, req.Attempt, os.Getpid())}
	send := func(value any) {
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		answer.Text = string(b)
	}
	switch req.Role {
	case "discussion":
		answer.Text = "I can work independently on the two modules."
	case "planning":
		if len(req.Discussion) < 3 || !strings.Contains(req.Discussion[0].Text, "PRIVATE_MAIN_ONLY") {
			t.Fatal("the main Agent did not get its project discussion")
		}
		send(Proposal{"Update the two modules", []Ticket{
			{ID: "alpha", Title: "Alpha", Brief: "Update alpha", Agent: "dev-one", Write: []string{"alpha.txt", "new.txt"}, Knowledge: []string{"rules.md"}, Checks: []string{"alpha"}},
			{ID: "beta", Title: "Beta", Brief: "Update beta and move the maintenance script", Agent: "dev-two", Write: []string{"beta.txt", "old.txt", renameSource, renameTarget}, Checks: []string{"beta"}},
		}})
	case "development":
		if len(req.Discussion) != 0 || req.Files["private.txt"] != "" {
			t.Fatal("unselected discussion or file passed to worker")
		}
		id := req.Ticket.ID
		if req.Attempt == 1 {
			if err := os.WriteFile(filepath.Join(dir, id+"-started"), []byte("started"), 0600); err != nil {
				t.Fatal(err)
			}
			other := "alpha"
			if id == "alpha" {
				other = "beta"
			}
			deadline := time.Now().Add(4 * time.Second)
			for {
				_, err := os.Stat(filepath.Join(dir, other+"-started"))
				if err == nil {
					break
				}
				if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
					t.Fatal("parallel worker did not start")
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		alpha, beta, added := "alpha after\n", "beta after\n", "new artifact\n"
		if id == "alpha" {
			if req.Files["rules.md"] != "Alpha acceptance rules\n" || req.Files["beta.txt"] != "" || len(req.Comments) != 1 {
				t.Fatal("worker received incorrect selected context")
			}
			if req.Attempt > 1 {
				if !strings.Contains(req.Prior, "leading spacing") || req.Patch == "" {
					t.Fatal("revision did not receive precise earlier feedback and version")
				}
				added += "\n"
			}
			send(map[string][]Change{"changes": {{Path: "alpha.txt", Content: &alpha}, {Path: "new.txt", Content: &added}}})
		} else {
			if req.Files["beta.txt"] != "beta before\n" || req.Files["rules.md"] != "" || len(req.Comments) != 0 {
				t.Fatal("beta did not receive the approved committed inputs")
			}
			if req.Files[renameSource] != renameText || !strings.Contains(req.Instructions, "rename_from") {
				t.Fatal("worker did not receive the approved rename input and format")
			}
			send(map[string][]Change{"changes": {{Path: "beta.txt", Content: &beta}, {Path: "old.txt"}, {Path: renameTarget, RenameFrom: renameSource}}})
		}
	case "review":
		if !domain.ValidDigest(req.Digest) || !allPassed(req.Tests) || req.Patch == "" || len(req.Discussion) > 0 {
			t.Fatal("review did not bind an exact tested candidate")
		}
		if req.Ticket.ID == "alpha" && req.Attempt == 1 {
			send(map[string]string{"verdict": "revise", "reason": "Correct leading spacing in the delivery."})
		} else {
			send(map[string]string{"verdict": "approve", "reason": "Selected changes and checks match the request."})
		}
	case "summary":
		answer.Text = "Two modules delivered and checked."
	default:
		t.Fatalf("unexpected Agent role %s", req.Role)
	}
	if err := json.NewEncoder(os.Stdout).Encode(answer); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}
