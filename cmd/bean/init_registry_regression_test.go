//go:build linux || darwin

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestRD01DuplicateProjectID(t *testing.T) {
	f := setup(t)
	owner := client.Client{Addr: f.addr, Token: f.owner}
	reg := domain.ProjectRegistration{ProjectID: "proj_fixture", Name: "fixture", InitialCommit: strings.Repeat("a", 40)}
	for _, remote := range []string{"ssh://", "file://", "https:///repo.git", "https://example.invalid/repo.git?token=fixture"} {
		invalid := reg
		invalid.GitRemote = remote
		if _, err := owner.RegisterProject(t.Context(), invalid); !errors.Is(err, domain.Invalid) {
			t.Fatalf("invalid remote %q: %v", remote, err)
		}
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := owner.RegisterProject(t.Context(), reg)
			results <- err
		}()
	}
	close(start)
	var created, duplicate int
	for range 2 {
		switch err := <-results; {
		case err == nil:
			created++
		case errors.Is(err, domain.KeyConflict):
			duplicate++
		default:
			t.Fatalf("unexpected registration error: %v", err)
		}
	}
	projects, err := owner.ListProjects(t.Context())
	if err != nil || created != 1 || duplicate != 1 || len(projects) != 1 || projects[0].ID != reg.ProjectID || projects[0].Name != reg.Name {
		t.Fatalf("expected one project and one conflict, got %d/%d, %+v, %v", created, duplicate, projects, err)
	}
}

func TestRD01ConcurrentLinkedInit(t *testing.T) {
	f := setup(t)
	repo, head := makeGitRepo(t, "parallel", "https://fixture-user:fixture-password@example.invalid/repo.git?token=fixture#fragment", true)
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "--detach", linked, head)
	start := make(chan struct{})
	type attempt struct {
		stderr string
		err    error
	}
	results := make(chan attempt, 2)
	for _, dir := range []string{repo, linked} {
		go func() {
			<-start
			_, stderr, err := runBeanCLI(t, f, dir, f.owner, "init")
			results <- attempt{stderr, err}
		}()
	}
	close(start)
	var created, duplicate int
	for range 2 {
		r := <-results
		switch {
		case r.err == nil:
			created++
		case strings.Contains(r.stderr, "already initialized"):
			duplicate++
		default:
			t.Fatalf("concurrent init: %v (%s)", r.err, r.stderr)
		}
	}
	owner := client.Client{Addr: f.addr, Token: f.owner}
	projects, err := owner.ListProjects(t.Context())
	if err != nil || created != 1 || duplicate != 1 || len(projects) != 1 || projects[0].GitRemote != "https://example.invalid/repo.git" {
		t.Fatalf("expected one shared project with public origin, got %d/%d, %+v, %v", created, duplicate, projects, err)
	}
	body, err := os.ReadFile(filepath.Join(repo, ".git", projectBindingFile))
	var binding domain.ProjectBinding
	if err != nil || json.Unmarshal(body, &binding) != nil || binding.ProjectID != projects[0].ID {
		t.Fatalf("common binding did not match the registered project: %+v (%v)", binding, err)
	}
}

func TestRD01RecoverLostRegistrationReceipt(t *testing.T) {
	f := setup(t)
	repo, head := makeGitRepo(t, "reconnect", "", true)
	upstream, err := url.Parse("http://" + f.addr)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	var posts atomic.Int32
	var lookupAvailable atomic.Bool
	temporaryFailure := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"unavailable"}`))
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) { temporaryFailure(w) }
	proxy.ModifyResponse = func(res *http.Response) error {
		if res.Request.Method == http.MethodPost && res.StatusCode == http.StatusCreated {
			return errors.New("fixture dropped committed registration response")
		}
		return nil
	}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost {
			posts.Add(1)
		} else if !lookupAvailable.Load() {
			temporaryFailure(w)
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	defer endpoint.Close()
	viaProxy := &fixture{addr: strings.TrimPrefix(endpoint.URL, "http://")}
	if _, _, err := runBeanCLI(t, viaProxy, repo, f.owner, "init"); err == nil {
		t.Fatal("a lost response should leave the project registration pending")
	}
	owner := client.Client{Addr: f.addr, Token: f.owner}
	projects, err := owner.ListProjects(t.Context())
	if err != nil || len(projects) != 1 {
		t.Fatalf("the first registration should be committed before recovery: %+v (%v)", projects, err)
	}
	lookupAvailable.Store(true)
	if _, stderr, err := runBeanCLI(t, viaProxy, repo, f.main, "init"); err == nil || stderr != string(domain.Denied) {
		t.Fatalf("main could recover an owner registration: %v (%s)", err, stderr)
	}
	out, stderr, err := runBeanCLI(t, viaProxy, repo, f.owner, "init")
	var recovered domain.Project
	if err != nil || json.Unmarshal([]byte(out), &recovered) != nil || recovered.ID != projects[0].ID || recovered.InitialCommit != head || posts.Load() != 1 {
		t.Fatalf("expected the original receipt with exactly one POST, got %+v (%v, %s, %d POSTs)", recovered, err, stderr, posts.Load())
	}
}
