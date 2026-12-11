package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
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

func TestInterruptedAttemptsRecoverOnlyTheirOwnDurableResult(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	i := Issue{Number: 1, Digest: strings.Repeat("a", 64), Approved: true, Phase: "working",
		Plan: Plan{Proposal: Proposal{Tickets: []Ticket{{ID: "saved"}, {ID: "lost"}}}, Config: Config{Parallelism: 2}},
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
	jobs, err := s.claim(0)
	if err != nil || len(jobs) != 2 || jobs[1].ticket.ID != "lost" || jobs[1].attempt != 2 {
		t.Fatalf("retry did not reserve a new attempt %+v %v", jobs, err)
	}
	if err = s.record(&jobs[1].issue, "running", "lost", 1, nil); err == nil {
		t.Fatal("old attempt replaced the new attempt")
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
	runGit := func(args ...string) {
		t.Helper()
		if _, err := git(ctx, repo, nil, args...); err != nil {
			t.Fatal(err)
		}
	}
	runGit("init", "-q")
	testFile(repo, "alpha.txt", "alpha before\n")
	testFile(repo, "beta.txt", "beta before\n")
	testFile(repo, "old.txt", "deprecated\n")
	testFile(repo, "README.md", "Official project description\n")
	testFile(repo, "rules.md", "Alpha acceptance rules\n")
	testFile(repo, "private.txt", "PRIVATE_FIXTURE_NEVER_SENT\n")
	runGit("add", ".")
	runGit("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Initial commit")
	testFile(repo, "beta.txt", "owner uncommitted edit\n")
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
			"beta":  {Argv: []string{"/bin/sh", "-c", "test \"$(cat beta.txt)\" = 'beta after' && test ! -e old.txt"}},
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
	c, err := store.openCandidate(i.Number, "integration", 1)
	if err != nil || len(c.Changes) != 4 || len(c.Tests) != 2 || !allPassed(c.Tests) || digest(c) != i.Final {
		t.Fatalf("incorrect final receipt %+v %v", c, err)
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
	got, err := os.ReadFile(filepath.Join(repo, "beta.txt"))
	if err != nil || string(got) != "owner uncommitted edit\n" {
		t.Fatal("owner working copy changed", err)
	}
	checkout, err := makeTree(ctx, repo, parent, i.Plan.Base)
	if err != nil {
		t.Fatal(err)
	}
	defer checkout.close()
	if _, err = git(ctx, checkout.dir, c.Patch, "apply", "--check", "-"); err != nil {
		t.Fatal("candidate patch cannot replay on its recorded Git base", err)
	}
	t.Logf("one plan, two concurrent initial workers, three candidates, independent A/B review and exact final receipt %s", i.Final)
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
			{ID: "beta", Title: "Beta", Brief: "Update beta", Agent: "dev-two", Write: []string{"beta.txt", "old.txt"}, Checks: []string{"beta"}},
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
			send(map[string][]Change{"changes": {{"alpha.txt", &alpha}, {"new.txt", &added}}})
		} else {
			if req.Files["beta.txt"] != "beta before\n" || req.Files["rules.md"] != "" || len(req.Comments) != 0 {
				t.Fatal("beta did not receive the approved committed inputs")
			}
			send(map[string][]Change{"changes": {{"beta.txt", &beta}, {"old.txt", nil}}})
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
