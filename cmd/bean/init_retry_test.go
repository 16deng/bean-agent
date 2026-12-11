package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestRD01ConcurrentInitFromLinkedWorktree(t *testing.T) {
	f := setup(t)
	repo, _ := makeGitRepo(t, "shared", "", true)
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "-b", "linked", linked)

	started, finish := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	var posts atomic.Int32
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: f.addr})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && posts.Add(1) == 1 {
			close(started)
			<-finish
		}
		proxy.ServeHTTP(w, r)
	}))
	defer server.Close()
	defer release()
	front := &fixture{addr: server.Listener.Addr().String()}

	first := make(chan error, 1)
	go func() {
		_, _, err := runBeanCLI(t, front, repo, f.owner, "init")
		first <- err
	}()
	select {
	case <-started:
	case err := <-first:
		t.Fatalf("first init never reached the control service: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("first init never started")
	}
	if _, stderr, err := runBeanCLI(t, front, linked, f.owner, "init"); err == nil ||
		!strings.Contains(stderr, "initialization is already running") {
		t.Fatalf("concurrent init: err=%v, stderr=%q", err, stderr)
	}
	release()
	if err := <-first; err != nil {
		t.Fatal(err)
	}

	c := client.Client{Addr: f.addr, Token: f.owner}
	projects, err := c.ListProjects(t.Context())
	if err != nil || len(projects) != 1 || posts.Load() != 1 {
		t.Fatalf("project rows=%d, registrations=%d, err=%v", len(projects), posts.Load(), err)
	}
	raw, err := os.ReadFile(filepath.Join(repo, ".git", projectBindingFile))
	var binding domain.ProjectBinding
	if err != nil || json.Unmarshal(raw, &binding) != nil || binding.ProjectID != projects[0].ID {
		t.Fatalf("incomplete Git binding: %v", err)
	}
}

func TestRD01InitRecoversCommittedRegistrationAfterLostReply(t *testing.T) {
	f := setup(t)
	const remote = "https://example.invalid/bean/fixture.git"
	repo, initial := makeGitRepo(t, "recover", remote, true)
	path := filepath.Join(repo, ".git", projectBindingFile)
	discarded := errors.New("discard the first successful registration response")
	var posts atomic.Int32
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: f.addr})
	proxy.ModifyResponse = func(r *http.Response) error {
		if r.Request.Method == http.MethodPost && r.StatusCode == http.StatusCreated && posts.Add(1) == 1 {
			return discarded
		}
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		if errors.Is(err, discarded) {
			conn, _, hijackErr := http.NewResponseController(w).Hijack()
			if hijackErr == nil {
				_ = conn.Close()
				return
			}
		}
		http.Error(w, "test proxy error", http.StatusBadGateway)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	front := &fixture{addr: server.Listener.Addr().String()}
	c := client.Client{Addr: f.addr, Token: f.owner}

	if _, stderr, err := runBeanCLI(t, front, repo, f.owner, "init", "--name", "Frozen"); err == nil ||
		!strings.Contains(stderr, "rerun bean init to recover") {
		t.Fatalf("init with lost response: err=%v, stderr=%q", err, stderr)
	}
	projects, err := c.ListProjects(t.Context())
	if err != nil || len(projects) != 1 {
		t.Fatalf("expected one committed project, got %d: %v", len(projects), err)
	}
	original := projects[0]
	raw, err := os.ReadFile(path)
	var pending projectInitMarker
	if err != nil || json.Unmarshal(raw, &pending) != nil || pending.Pending == nil ||
		pending.Pending.Binding.ProjectID != original.ID || bytes.Contains(raw, []byte(remote)) {
		t.Fatalf("missing or invalid private pending registration: %v", err)
	}

	// Replaying a different payload under the same identity must leave the
	// prior row unchanged. A denied caller cannot remove its pending marker.
	_, err = c.RegisterProject(t.Context(), domain.ProjectRegistration{
		ProjectID: original.ID, Name: "Changed", InitialCommit: initial, GitRemote: remote,
	})
	if !errors.Is(err, domain.KeyConflict) {
		t.Fatalf("changed request: got %v, want %v", err, domain.KeyConflict)
	}
	if _, stderr, err := runBeanCLI(t, front, repo, f.main, "init"); err == nil || stderr != string(domain.Denied) {
		t.Fatalf("non-owner retry: err=%v, stderr=%q", err, stderr)
	}
	if retained, err := os.ReadFile(path); err != nil || !bytes.Equal(retained, raw) {
		t.Fatalf("denied retry changed pending registration: %v", err)
	}
	if _, stderr, err := runBeanCLI(t, f, repo, f.owner, "init"); err == nil ||
		!strings.Contains(stderr, "resume project initialization with its original control address") {
		t.Fatalf("pending init at a different address: err=%v, stderr=%q", err, stderr)
	}

	// A different checkout now points at a later commit. The resumed
	// registration across the linked worktree still uses the first payload.
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "-b", "later", linked)
	runGit(t, linked, "commit", "--allow-empty", "-m", "later")
	out, stderr, err := runBeanCLI(t, front, linked, f.owner, "init")
	var receipt domain.Project
	if err != nil || json.Unmarshal([]byte(out), &receipt) != nil ||
		receipt.ID != original.ID || receipt.Name != "Frozen" || receipt.InitialCommit != initial ||
		!receipt.CreatedAt.Equal(original.CreatedAt) {
		t.Fatalf("resumed registration: err=%v, stderr=%q, receipt=%+v", err, stderr, receipt)
	}
	projects, err = c.ListProjects(t.Context())
	if err != nil || len(projects) != 1 || posts.Load() != 2 {
		t.Fatalf("project rows=%d, acknowledged registrations=%d, err=%v", len(projects), posts.Load(), err)
	}
	final, err := os.ReadFile(path)
	var binding domain.ProjectBinding
	if err != nil || json.Unmarshal(final, &binding) != nil || binding.ProjectID != original.ID ||
		bytes.Contains(final, []byte(`"pending"`)) {
		t.Fatalf("resumed binding is incomplete: %v", err)
	}
	if _, stderr, err := runBeanCLI(t, front, repo, f.owner, "init"); err == nil ||
		!strings.Contains(stderr, "already initialized") || posts.Load() != 2 {
		t.Fatalf("completed init was repeated: err=%v, stderr=%q", err, stderr)
	}
}

func TestRD01InitLeavesReplacementRepositoryUntouched(t *testing.T) {
	for _, tc := range []struct {
		outcome string
		linked  bool
	}{
		{"committed", false}, {"denied", false}, {"linked-committed", true}, {"linked-denied", true},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			f := setup(t)
			repo, initial := makeGitRepo(t, "original", "", true)
			replacement, _ := makeGitRepo(t, "replacement", "", true)
			if _, stderr, err := runBeanCLI(t, f, replacement, f.owner, "init"); err != nil {
				t.Fatalf("prepare replacement binding: %v (%s)", err, stderr)
			}
			bindingFile := func(dir string) string {
				return filepath.Join(runGit(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir"), projectBindingFile)
			}
			mainA, mainB := repo, replacement
			if tc.linked {
				repo, replacement = filepath.Join(t.TempDir(), "a-linked"), filepath.Join(t.TempDir(), "b-linked")
				runGit(t, mainA, "worktree", "add", "--detach", repo)
				runGit(t, mainB, "worktree", "add", "--detach", replacement)
			}
			path := bindingFile(replacement)
			otherBinding, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			responded, finish := make(chan int, 1), make(chan struct{})
			release := sync.OnceFunc(func() { close(finish) })
			var held atomic.Bool
			proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: f.addr})
			proxy.ModifyResponse = func(r *http.Response) error {
				if r.Request.Method == http.MethodPost && !held.Swap(true) {
					responded <- r.StatusCode
					<-finish
				}
				return nil
			}
			server := httptest.NewServer(proxy)
			defer server.Close()
			defer release()
			front := &fixture{addr: server.Listener.Addr().String()}
			token, wantStatus := f.owner, http.StatusCreated
			if strings.HasSuffix(tc.outcome, "denied") {
				token, wantStatus = f.main, http.StatusForbidden
			}
			first := make(chan error, 1)
			go func() {
				_, _, err := runBeanCLI(t, front, repo, token, "init")
				first <- err
			}()
			select {
			case status := <-responded:
				if status != wantStatus {
					t.Fatalf("got HTTP %d, want HTTP %d", status, wantStatus)
				}
			case err := <-first:
				t.Fatalf("init never received the held response: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("no held registration response")
			}

			original := filepath.Join(t.TempDir(), "moved")
			before, err := os.ReadFile(bindingFile(repo))
			if err != nil {
				t.Fatal(err)
			}
			if tc.linked {
				runGit(t, mainA, "worktree", "move", repo, original)
				runGit(t, mainB, "worktree", "move", replacement, repo)
			} else {
				if err := os.Rename(repo, original); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(replacement, repo); err != nil {
					t.Fatal(err)
				}
			}
			release()
			if err := <-first; err == nil {
				t.Fatal("init succeeded after the Git directory was replaced")
			}
			got, err := os.ReadFile(bindingFile(repo))
			if err != nil || !bytes.Equal(got, otherBinding) {
				t.Fatalf("replacement binding changed: %v", err)
			}
			got, err = os.ReadFile(bindingFile(original))
			if err != nil || !bytes.Equal(got, before) {
				t.Fatalf("original pending binding changed: %v", err)
			}

			out, stderr, err := runBeanCLI(t, front, original, f.owner, "init")
			var receipt domain.Project
			if err != nil || json.Unmarshal([]byte(out), &receipt) != nil || receipt.InitialCommit != initial {
				t.Fatalf("resume from moved original: err=%v, stderr=%q, receipt=%+v", err, stderr, receipt)
			}
			c := client.Client{Addr: f.addr, Token: f.owner}
			projects, err := c.ListProjects(t.Context())
			if err != nil || len(projects) != 2 {
				t.Fatalf("expected one project per repository, got %d: %v", len(projects), err)
			}
		})
	}
}
