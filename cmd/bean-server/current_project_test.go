//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestRD01CurrentProjectCLI(t *testing.T) {
	repo, commit := makeGitRepo(t, "current-project", "", true)
	linked := filepath.Join(t.TempDir(), "linked-project")
	runGit(t, repo, "worktree", "add", "--detach", linked, "HEAD")
	sub := filepath.Join(linked, "nested")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	bindingPath := filepath.Join(repo, ".git", projectBindingFile)
	record := domain.Project{ID: "proj_fixture", Name: "current-project", InitialCommit: commit}
	var requests atomic.Int32
	var otherCommit atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-main" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/v1/projects":
			_ = json.NewEncoder(w).Encode(map[string]any{"projects": []domain.Project{record}})
		case "/v1/projects/proj_fixture":
			response := record
			if otherCommit.Load() {
				response.InitialCommit = strings.Repeat("f", 40)
			}
			_ = json.NewEncoder(w).Encode(response)
		default:
			t.Errorf("unexpected project path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	f := &fixture{addr: addr}
	binding := domain.ProjectBinding{
		ProjectID: record.ID, Name: record.Name, ControlAddr: addr, InitialCommit: commit,
	}
	write := func(value any) []byte {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bindingPath, encoded, 0600); err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	wantLocalFailure := func(dir, want string, args ...string) {
		t.Helper()
		before := requests.Load()
		stdout, stderr, err := runBeanCLI(t, f, dir, "fixture-main", args...)
		if err == nil || stdout != "" || !strings.Contains(stderr, want) || requests.Load() != before {
			t.Fatalf("wanted local rejection %q with no request, got stdout %q, stderr %q, error %v", want, stdout, stderr, err)
		}
	}

	wantLocalFailure(repo, "not registered", "projects", "--current")
	wantLocalFailure(t.TempDir(), "not a git repository", "projects", "--current")
	wantLocalFailure(repo, "usage: bean projects", "projects", "--current", ".", "extra")
	write(map[string]any{"pending": map[string]any{
		"control_addr": addr,
		"request":      domain.ProjectRegistration{ProjectID: record.ID, Name: record.Name, InitialCommit: commit},
	}})
	wantLocalFailure(repo, "registration is pending", "projects", "--current")
	write(map[string]any{})
	wantLocalFailure(repo, "invalid Git project binding", "projects", "--current")
	write(map[string]string{"project_id": binding.ProjectID, "control_addr": binding.ControlAddr, "initial_commit": binding.InitialCommit})
	wantLocalFailure(repo, "invalid Git project binding", "projects", "--current")
	for _, name := range []string{" ", "bad\nname", strings.Repeat("x", 129)} {
		badName := binding
		badName.Name = name
		write(badName)
		wantLocalFailure(repo, "invalid Git project binding", "projects", "--current")
	}
	mismatch := binding
	mismatch.ControlAddr = "127.0.0.1:1"
	write(mismatch)
	wantLocalFailure(repo, "does not match BEAN_ADDR", "projects", "--current")

	wantBinding := write(binding)
	for _, args := range [][]string{
		{"projects", "--current"},
		{"projects", "--current", repo},
		{"projects", record.ID},
	} {
		stdout, stderr, err := runBeanCLI(t, f, sub, "fixture-main", args...)
		var p domain.Project
		if err != nil || json.Unmarshal([]byte(stdout), &p) != nil || p.ID != record.ID || p.InitialCommit != commit {
			t.Fatalf("%v: stdout=%q stderr=%q err=%v", args, stdout, stderr, err)
		}
	}
	stdout, stderr, err := runBeanCLI(t, f, sub, "fixture-main", "projects")
	var list struct{ Projects []domain.Project }
	if err != nil || json.Unmarshal([]byte(stdout), &list) != nil || len(list.Projects) != 1 || list.Projects[0].ID != record.ID {
		t.Fatalf("project list: stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}

	otherCommit.Store(true)
	stdout, stderr, err = runBeanCLI(t, f, sub, "fixture-main", "projects", "--current")
	if err == nil || stdout != "" || !strings.Contains(stderr, "control record does not match") {
		t.Fatalf("mismatched project: stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	got, err := os.ReadFile(bindingPath)
	if err != nil || !bytes.Equal(got, wantBinding) {
		t.Fatalf("read-only query changed binding: %s, %v", got, err)
	}
	if status := runGit(t, linked, "status", "--porcelain"); status != "" {
		t.Fatalf("read-only query changed worktree: %s", status)
	}
}

func TestRD01CurrentProjectPostgres(t *testing.T) {
	f := setup(t)
	repo, commit := makeGitRepo(t, "registry-current", "", true)
	created, stderr, err := runBeanCLI(t, f, repo, f.owner, "init")
	var initial domain.Project
	if err != nil || json.Unmarshal([]byte(created), &initial) != nil || initial.InitialCommit != commit {
		t.Fatalf("register repo: stdout=%q stderr=%q err=%v", created, stderr, err)
	}
	linked := filepath.Join(t.TempDir(), "registry-linked")
	runGit(t, repo, "worktree", "add", "--detach", linked, "HEAD")
	for _, dir := range []string{repo, linked} {
		out, stderr, err := runBeanCLI(t, f, dir, f.main, "projects", "--current")
		var found domain.Project
		if err != nil || json.Unmarshal([]byte(out), &found) != nil || found.ID != initial.ID || found.InitialCommit != commit {
			t.Fatalf("current project (%s): stdout=%q stderr=%q err=%v", dir, out, stderr, err)
		}
	}
}
