package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Bean Test",
		"GIT_AUTHOR_EMAIL=bean-test@example.invalid",
		"GIT_COMMITTER_NAME=Bean Test",
		"GIT_COMMITTER_EMAIL=bean-test@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func makeGitRepo(t *testing.T, name, remote string, withCommit bool) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-b", "main")
	if remote != "" {
		runGit(t, dir, "remote", "add", "origin", remote)
	}
	if !withCommit {
		return dir, ""
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# "+name+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "README.md")
	runGit(t, dir, "commit", "-m", "initial commit")
	return dir, runGit(t, dir, "rev-parse", "HEAD")
}

func runBeanCLI(t *testing.T, f *fixture, dir, token string, args ...string) (string, string, error) {
	t.Helper()
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, prog, args...)
	cmd.Dir = dir
	env := []string{
		"BEAN_TEST_CLI=1",
		"BEAN_ADDR=" + f.addr,
		"PATH=" + os.Getenv("PATH"),
	}
	if token != "" {
		env = append(env, "BEAN_TOKEN="+token)
	}
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	return strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()), err
}

func TestRD01MultiProjectInitAndQuery(t *testing.T) {
	f := setup(t)

	// 1. Non-git directory is rejected before creating any project.
	nonGit := t.TempDir()
	if _, stderr, err := runBeanCLI(t, f, nonGit, f.owner, "init"); err == nil || !strings.Contains(stderr, "not a git repository") {
		t.Fatalf("non-git init: err=%v stderr=%q", err, stderr)
	}

	// 2. Empty git repository (no commits) is rejected.
	emptyRepo, _ := makeGitRepo(t, "empty-repo", "", false)
	if _, stderr, err := runBeanCLI(t, f, emptyRepo, f.owner, "init"); err == nil || !strings.Contains(stderr, "no commits yet") {
		t.Fatalf("empty-repo init: err=%v stderr=%q", err, stderr)
	}

	// 3. Valid git repositories for normal and auth rejection tests.
	repoA, commitA := makeGitRepo(t, "alpha-service", "https://example.invalid/16deng/alpha-service.git", true)
	repoB, commitB := makeGitRepo(t, "beta-tool", "", true)

	// 4. Main (non-owner) token cannot register a project and must not write a binding file.
	if _, stderr, err := runBeanCLI(t, f, repoA, f.main, "init"); err == nil || stderr != string(domain.Denied) {
		t.Fatalf("main token init: err=%v stderr=%q, want %q", err, stderr, domain.Denied)
	}
	bindingA := filepath.Join(repoA, ".git", projectBindingFile)
	if _, err := os.Stat(bindingA); !os.IsNotExist(err) {
		t.Fatalf("binding file should not exist after denied init: %v", err)
	}

	// 5. Invalid token is rejected with unauthenticated.
	if _, stderr, err := runBeanCLI(t, f, repoA, "wrong-token", "init"); err == nil || stderr != "unauthenticated" {
		t.Fatalf("invalid token init: err=%v stderr=%q", err, stderr)
	}

	// 6. Owner registers repoA and repoB.
	outA, stderr, err := runBeanCLI(t, f, repoA, f.owner, "init")
	if err != nil {
		t.Fatalf("init repoA failed: %v (%s)", err, stderr)
	}
	var projA domain.Project
	if err := json.Unmarshal([]byte(outA), &projA); err != nil {
		t.Fatalf("decode projA: %v (%s)", err, outA)
	}
	if !domain.ValidProjectID(projA.ID) || projA.Name != "alpha-service" || projA.GitRemote != "https://example.invalid/16deng/alpha-service.git" || projA.InitialCommit != commitA || projA.CreatedBy != "owner" {
		t.Fatalf("unexpected projA: %+v", projA)
	}

	// Working tree must remain completely clean.
	if status := runGit(t, repoA, "status", "--porcelain"); status != "" {
		t.Fatalf("git status after init is dirty: %q", status)
	}

	// Binding file in .git/bean-project.json must match projA.
	rawBinding, err := os.ReadFile(bindingA)
	if err != nil {
		t.Fatalf("read bindingA: %v", err)
	}
	var gotBinding domain.ProjectBinding
	if err := json.Unmarshal(rawBinding, &gotBinding); err != nil {
		t.Fatalf("decode bindingA: %v", err)
	}
	if gotBinding.ProjectID != projA.ID || gotBinding.Name != projA.Name || gotBinding.InitialCommit != commitA || gotBinding.ControlAddr != f.addr {
		t.Fatalf("unexpected bindingA: %+v", gotBinding)
	}

	// 7. Re-initializing repoA or a linked worktree of repoA is rejected and keeps original binding.
	if _, stderr, err := runBeanCLI(t, f, repoA, f.owner, "init"); err == nil || !strings.Contains(stderr, "already initialized") {
		t.Fatalf("re-init repoA: err=%v stderr=%q", err, stderr)
	}
	wtA := filepath.Join(t.TempDir(), "alpha-wt")
	runGit(t, repoA, "worktree", "add", "-b", "wt-branch", wtA)
	if _, stderr, err := runBeanCLI(t, f, wtA, f.owner, "init"); err == nil || !strings.Contains(stderr, "already initialized") {
		t.Fatalf("re-init linked worktree: err=%v stderr=%q", err, stderr)
	}

	// 8. Register repoB with custom --name.
	outB, stderr, err := runBeanCLI(t, f, repoB, f.owner, "init", "--name", "Beta Custom")
	if err != nil {
		t.Fatalf("init repoB failed: %v (%s)", err, stderr)
	}
	var projB domain.Project
	if err := json.Unmarshal([]byte(outB), &projB); err != nil {
		t.Fatalf("decode projB: %v (%s)", err, outB)
	}
	if !domain.ValidProjectID(projB.ID) || projB.ID == projA.ID || projB.Name != "Beta Custom" || projB.InitialCommit != commitB {
		t.Fatalf("unexpected projB: %+v", projB)
	}

	// 9. Restart server and verify both projects persist across restarts for owner and main.
	f.stop()
	f.start()

	for _, tok := range []string{f.owner, f.main} {
		listOut, stderr, err := runBeanCLI(t, f, f.root, tok, "projects")
		if err != nil {
			t.Fatalf("list projects failed: %v (%s)", err, stderr)
		}
		var listResp struct {
			Projects []domain.Project `json:"projects"`
		}
		if err := json.Unmarshal([]byte(listOut), &listResp); err != nil {
			t.Fatalf("decode list: %v (%s)", err, listOut)
		}
		if len(listResp.Projects) != 2 || listResp.Projects[0].ID != projA.ID || listResp.Projects[1].ID != projB.ID {
			t.Fatalf("unexpected persisted projects: %+v", listResp.Projects)
		}

		getOut, stderr, err := runBeanCLI(t, f, f.root, tok, "projects", projA.ID)
		if err != nil {
			t.Fatalf("get projA failed: %v (%s)", err, stderr)
		}
		var fetched domain.Project
		if err := json.Unmarshal([]byte(getOut), &fetched); err != nil {
			t.Fatalf("decode fetched projA: %v", err)
		}
		if fetched.ID != projA.ID || fetched.Name != projA.Name || fetched.InitialCommit != projA.InitialCommit {
			t.Fatalf("fetched projA mismatch: got %+v want %+v", fetched, projA)
		}
	}

	// 10. Missing project ID -> not_found; malformed project ID -> invalid_request.
	if _, stderr, err := runBeanCLI(t, f, f.root, f.owner, "projects", "proj_0000000000000000"); err == nil || stderr != string(domain.Missing) {
		t.Fatalf("missing project: err=%v stderr=%q, want %q", err, stderr, domain.Missing)
	}
	if _, stderr, err := runBeanCLI(t, f, f.root, f.owner, "projects", "INVALID!"); err == nil || stderr != string(domain.Invalid) {
		t.Fatalf("invalid project id: err=%v stderr=%q, want %q", err, stderr, domain.Invalid)
	}
}
