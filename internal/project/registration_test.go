//go:build linux || darwin

package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

type registrationFixture struct {
	post func(context.Context, domain.ProjectRegistration) (domain.Project, error)
	get  func(context.Context, string) (domain.Project, error)
}

func (f registrationFixture) RegisterProject(ctx context.Context, request domain.ProjectRegistration) (domain.Project, error) {
	return f.post(ctx, request)
}

func (f registrationFixture) ProjectRegistrationReceipt(ctx context.Context, id string) (domain.Project, error) {
	return f.get(ctx, id)
}

func registrationGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitWTRunContext(t.Context(), dir, "", nil, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func registrationCommit(t *testing.T, dir string) string {
	t.Helper()
	registrationGit(t, dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "fixture")
	return registrationGit(t, dir, "rev-parse", "HEAD")
}

func fixtureProject(request domain.ProjectRegistration) domain.Project {
	return domain.Project{ID: request.ProjectID, Name: request.Name, GitRemote: request.GitRemote,
		InitialCommit: request.InitialCommit, CreatedBy: "owner", CreatedAt: time.Unix(42, 0).UTC()}
}

func TestRepositoryRegistrationResendsItsOriginalIntent(t *testing.T) {
	root := t.TempDir()
	registrationGit(t, root, "init", "--template=", "--object-format=sha256")
	initial := registrationCommit(t, root)
	registrationGit(t, root, "remote", "add", "origin", "ssh://git:fixture-password@example.invalid/fixture.git?token=fixture-token#fragment")
	path := filepath.Join(root, ".git", BindingFile)
	const addr = "127.0.0.1:8389"
	var posted []domain.ProjectRegistration
	var reads int
	registry := registrationFixture{
		post: func(_ context.Context, reg domain.ProjectRegistration) (domain.Project, error) {
			posted = append(posted, reg)
			if len(posted) == 1 {
				return domain.Project{}, errors.New("fixture lost the request before registration")
			}
			return fixtureProject(reg), nil
		},
		get: func(_ context.Context, id string) (domain.Project, error) {
			reads++
			if len(posted) != 1 || id != posted[0].ProjectID {
				t.Fatalf("lookup did not use the original registry ID %q", id)
			}
			if reads == 2 {
				return domain.Project{}, domain.Denied
			}
			if reads == 3 {
				wrong := fixtureProject(posted[0])
				wrong.CreatedBy = "main"
				return wrong, nil
			}
			return domain.Project{}, domain.Missing
		},
	}
	if _, err := RegisterRepository(t.Context(), root, "  Requested Name  ", addr, registry); err == nil || len(posted) != 1 || reads != 1 {
		t.Fatalf("lost request: registrations %d, reads %d, err %v", len(posted), reads, err)
	}
	if !strings.HasPrefix(posted[0].ProjectID, "proj_") || posted[0].InitialCommit != initial ||
		posted[0].Name != "Requested Name" || posted[0].GitRemote != "ssh://git@example.invalid/fixture.git" {
		t.Fatalf("expected exact Git metadata and explicit name: %+v", posted[0])
	}
	staged, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var pending bindingDocument
	if err := json.Unmarshal(staged, &pending); err != nil || pending.ProjectBinding != nil || pending.Pending == nil ||
		pending.Pending.Request != posted[0] || bytes.Contains(staged, []byte("fixture-password")) || bytes.Contains(staged, []byte("fixture-token")) {
		t.Fatalf("pending binding must retain the request without a completed binding or credential: %v", err)
	}
	registrationGit(t, root, "remote", "set-url", "origin", "https://example.invalid/changed.git")
	if current := registrationCommit(t, root); current == initial {
		t.Fatal("fixture HEAD did not change before retry")
	}
	if _, err := RegisterRepository(t.Context(), root, "Changed Name", addr, registry); err == nil || reads != 1 {
		t.Fatal("a different explicit name should preserve the pending registration")
	}
	if _, err := RegisterRepository(t.Context(), root, "", "127.0.0.1:8390", registry); err == nil || reads != 1 {
		t.Fatal("a different endpoint should preserve the pending registration")
	}
	if _, err := RegisterRepository(t.Context(), root, "", addr, registry); !errors.Is(err, domain.Denied) || len(posted) != 1 {
		t.Fatalf("unauthorized recovery must stop before posting: %v", err)
	}
	if _, err := RegisterRepository(t.Context(), root, "", addr, registry); !errors.Is(err, domain.KeyConflict) {
		t.Fatalf("mismatched receipt should leave registration pending: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, staged) {
		t.Fatalf("mismatched receipt changed the original registration intent: %v", err)
	}
	got, err := RegisterRepository(t.Context(), root, "", addr, registry)
	if err != nil || got != fixtureProject(posted[0]) || len(posted) != 2 || posted[0] != posted[1] || reads != 4 {
		t.Fatalf("retry must reuse the same registration: %+v, registrations %d, reads %d, err %v", got, len(posted), reads, err)
	}
	want := domain.ProjectBinding{ProjectID: got.ID, Name: "Requested Name", ControlAddr: addr, InitialCommit: initial}
	value, err := json.MarshalIndent(want, "", "  ")
	if content, readErr := os.ReadFile(path); err != nil || readErr != nil || !bytes.Equal(content, append(value, '\n')) {
		t.Fatalf("expected the original completed binding format: %v %v", err, readErr)
	}
}

func TestRepositoryRegistrationWaitsOnTheCommonDirectory(t *testing.T) {
	root := t.TempDir()
	registrationGit(t, root, "init", "--template=")
	commit := registrationCommit(t, root)
	linked := filepath.Join(t.TempDir(), "linked")
	registrationGit(t, root, "worktree", "add", "--detach", linked, commit)
	entered, release := make(chan struct{}, 2), make(chan struct{})
	registry := registrationFixture{
		post: func(ctx context.Context, reg domain.ProjectRegistration) (domain.Project, error) {
			entered <- struct{}{}
			select {
			case <-release:
				return fixtureProject(reg), nil
			case <-ctx.Done():
				return domain.Project{}, ctx.Err()
			}
		},
		get: func(context.Context, string) (domain.Project, error) {
			t.Error("a second registration reached control before the first returned")
			return domain.Project{}, domain.Missing
		},
	}
	result := make(chan error, 1)
	const addr = "127.0.0.1:8389"
	go func() {
		_, err := RegisterRepository(t.Context(), root, "", addr, registry)
		result <- err
	}()
	select {
	case <-entered:
	case err := <-result:
		t.Fatalf("first registration did not reach control: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("first registration timed out")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	_, err := RegisterRepository(ctx, linked, "", addr, registry)
	cancel()
	close(release)
	if firstErr := <-result; firstErr != nil {
		t.Fatal(firstErr)
	}
	if !errors.Is(err, context.DeadlineExceeded) || len(entered) != 0 {
		t.Fatalf("linked init should only wait on the shared lock: %v", err)
	}
	if _, err := RegisterRepository(t.Context(), linked, "", addr, registry); err == nil || !strings.Contains(err.Error(), "already initialized") {
		t.Fatalf("linked init must see the completed binding: %v", err)
	}
}

func TestReadRepositoryBindingDistinguishesMissingMarker(t *testing.T) {
	root := t.TempDir()
	registrationGit(t, root, "init", "--template=")
	initial := registrationCommit(t, root)
	linked := filepath.Join(t.TempDir(), "linked")
	registrationGit(t, root, "worktree", "add", "--detach", linked, initial)
	path := filepath.Join(root, ".git", BindingFile)
	for _, dir := range []string{root, linked} {
		if _, err := ReadRepositoryBinding(t.Context(), dir); !errors.Is(err, ErrUnregisteredProject) || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing marker in %s: %v", dir, err)
		}
	}
	checkRejected := func(dir string) {
		t.Helper()
		if _, err := ReadRepositoryBinding(t.Context(), dir); err == nil || errors.Is(err, ErrUnregisteredProject) {
			t.Fatalf("must reject without classifying as unregistered: %v", err)
		}
	}
	checkRejected(t.TempDir())

	binding := domain.ProjectBinding{ProjectID: "proj_fixture", Name: "Fixture", ControlAddr: "127.0.0.1:8389", InitialCommit: initial}
	pending := bindingDocument{Pending: &registrationIntent{
		ControlAddr: binding.ControlAddr,
		Request:     domain.ProjectRegistration{ProjectID: binding.ProjectID, Name: binding.Name, InitialCommit: initial},
	}}
	writeMarker := func(value any) {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeMarker(pending)
	checkRejected(linked)
	writeMarker(map[string]string{"unexpected": "corrupt marker"})
	checkRejected(root)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing-fixture", path); err != nil {
		t.Fatal(err)
	}
	checkRejected(linked)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	writeMarker(binding)
	got, err := ReadRepositoryBinding(t.Context(), linked)
	if err != nil || got != binding {
		t.Fatalf("completed binding in linked worktree: %+v, %v", got, err)
	}
}
