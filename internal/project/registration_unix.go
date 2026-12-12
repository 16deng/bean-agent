//go:build linux || darwin

package project

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"golang.org/x/sys/unix"
)

const bindingScratch = ".bean-project.json.tmp"
const maxBindingBytes = 32 << 10

type bindingDocument struct {
	*domain.ProjectBinding
	Pending *registrationIntent `json:"pending,omitempty"`
}

type registrationIntent struct {
	ControlAddr string                     `json:"control_addr"`
	Request     domain.ProjectRegistration `json:"request"`
}

// RegisterRepository serializes linked-worktree initialization on their Git
// common directory and preserves the requested identity before contacting control.
func RegisterRepository(ctx context.Context, dir, name, controlAddr string, registry Registry) (domain.Project, error) {
	var zero domain.Project
	worktree, gitDir, err := repositoryBindingDirectories(ctx, dir)
	if err != nil {
		return zero, err
	}
	host, err := Open(gitDir)
	if err != nil {
		return zero, err
	}
	defer host.Close()
	fd := int(host.root.Fd())
	if err := lockRegistration(ctx, fd); err != nil {
		return zero, err
	}
	defer unix.Flock(fd, unix.LOCK_UN)

	name = strings.TrimSpace(name)
	doc, err := readBinding(host.root)
	resuming := err == nil
	switch {
	case resuming && doc.Pending == nil:
		return zero, fmt.Errorf("project already initialized (%s exists)", filepath.Join(gitDir, BindingFile))
	case errors.Is(err, os.ErrNotExist):
		if !validBindingAddress(controlAddr) {
			return zero, errors.New("BEAN_ADDR must include a numeric control port")
		}
		registration, err := registrationFromGit(ctx, worktree, name)
		if err != nil {
			return zero, err
		}
		doc.Pending = &registrationIntent{ControlAddr: controlAddr, Request: registration}
		if err := writeBinding(host.root, doc, nil); err != nil {
			return zero, err
		}
	case err != nil:
		return zero, err
	case doc.Pending.ControlAddr != controlAddr:
		return zero, errors.New("pending registration requires its original BEAN_ADDR")
	case name != "" && name != doc.Pending.Request.Name:
		return zero, errors.New("pending registration requires its original --name")
	}

	intent := *doc.Pending
	if resuming {
		if err := host.root.Sync(); err != nil {
			return zero, err
		}
		existing, err := registry.ProjectRegistrationReceipt(ctx, intent.Request.ProjectID)
		if err == nil {
			return finishBinding(host.root, intent, existing)
		}
		if !errors.Is(err, domain.Missing) {
			return zero, err
		}
	}
	registered, err := registry.RegisterProject(ctx, intent.Request)
	if err == nil {
		return finishBinding(host.root, intent, registered)
	}
	if errors.Is(err, domain.Invalid) || errors.Is(err, domain.Denied) || errors.Is(err, domain.Fault("unauthenticated")) {
		if !resuming {
			err = errors.Join(err, removeRejectedBinding(host.root, intent))
		}
		return zero, err
	}
	existing, lookupErr := registry.ProjectRegistrationReceipt(ctx, intent.Request.ProjectID)
	if lookupErr != nil {
		return zero, fmt.Errorf("registration of %s is unconfirmed. Retry bean init (%w)", intent.Request.ProjectID, errors.Join(err, lookupErr))
	}
	return finishBinding(host.root, intent, existing)
}

// WithGitWorktreeRegistration holds the repository's directory lock while
// change adds or removes a worktree. gitDir is Git's absolute common directory,
// shared by the main checkout and every linked worktree.
func WithGitWorktreeRegistration(ctx context.Context, gitDir string, change func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !filepath.IsAbs(gitDir) {
		return errors.New("Git common directory must be absolute")
	}
	dir, err := filepath.EvalSymlinks(gitDir)
	if err != nil {
		return err
	}
	host, err := Open(dir)
	if err != nil {
		return err
	}
	defer host.Close()
	fd := int(host.root.Fd())
	if err := lockRegistration(ctx, fd); err != nil {
		return err
	}
	defer unix.Flock(fd, unix.LOCK_UN)
	return change()
}

func validBindingAddress(addr string) bool {
	_, port, splitErr := net.SplitHostPort(addr)
	n, err := strconv.ParseUint(port, 10, 16)
	return splitErr == nil && err == nil && n != 0
}

func repositoryBindingDirectories(ctx context.Context, dir string) (string, string, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	top, err := gitWTRunContext(ctx, absDir, "", nil, "rev-parse", "--show-toplevel")
	if err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return "", "", fmt.Errorf("not a git repository: %s", absDir)
	}
	worktree, err := filepath.EvalSymlinks(strings.TrimSuffix(string(top), "\n"))
	if err != nil {
		return "", "", err
	}
	gitDir, err := repositoryCommonDirectory(ctx, worktree)
	if err != nil {
		return "", "", err
	}
	return worktree, gitDir, nil
}

func repositoryCommonDirectory(ctx context.Context, dir string) (string, error) {
	common, err := gitWTRunContext(ctx, dir, "", nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(strings.TrimSuffix(string(common), "\n"))
}

// ReadRepositoryBinding reads a completed binding shared by associated Git
// worktrees, and returns the canonical root of the selected worktree.
// Callers must match the binding to their project and verify the plan base.
func ReadRepositoryBinding(ctx context.Context, dir string) (string, domain.ProjectBinding, error) {
	var zero domain.ProjectBinding
	if err := ctx.Err(); err != nil {
		return "", zero, err
	}
	if dir == "" {
		return "", zero, domain.Invalid
	}
	// Resolve links before filepath.Abs cleans ".." across a worktree boundary.
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", zero, domain.Invalid
	}
	worktree, gitDir, err := repositoryBindingDirectories(ctx, dir)
	if err == nil && dir != worktree {
		// core.worktree can redirect --show-toplevel to a different repository.
		if selected, e := repositoryCommonDirectory(ctx, dir); e != nil || selected != gitDir {
			err = domain.Invalid
		}
	}
	if ctx.Err() != nil {
		return "", zero, ctx.Err()
	}
	if err != nil {
		return "", zero, domain.Invalid
	}
	host, err := Open(gitDir)
	if err != nil {
		return "", zero, domain.Unavailable
	}
	defer host.Close()
	doc, body, err := readBindingDocument(host.root)
	if errors.Is(err, os.ErrNotExist) {
		return "", zero, domain.Missing
	}
	if err != nil || !validBindingFields(body) {
		return "", zero, domain.BadArtifact
	}
	if doc.Pending != nil {
		return "", zero, domain.Pending
	}
	if doc.ProjectBinding == nil {
		return "", zero, domain.BadArtifact
	}
	binding := *doc.ProjectBinding
	registration := domain.ProjectRegistration{ProjectID: binding.ProjectID, Name: binding.Name, InitialCommit: binding.InitialCommit}
	if !validBindingAddress(binding.ControlAddr) || !domain.ValidProjectID(binding.ProjectID) || registration.Validate() != nil {
		return "", zero, domain.BadArtifact
	}
	return worktree, binding, nil
}

// The typed decoder checks the document shape, but encoding/json also accepts
// duplicate or case-folded keys and replaces malformed Unicode. Reject these
// ambiguities on verification without changing registration recovery.
func validBindingFields(body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		var raw json.RawMessage
		if err != nil || !ok || seen[name] || dec.Decode(&raw) != nil {
			return false
		}
		seen[name] = true
		switch name {
		case "pending", "request":
			if !validBindingFields(raw) {
				return false
			}
		case "project_id", "name", "control_addr", "initial_commit", "git_remote":
			if _, err := domain.DecodeWorkflowStoppedEvidence(raw); err != nil {
				return false
			}
		default:
			return false
		}
	}
	token, err := dec.Token()
	return err == nil && token == json.Delim('}')
}

func lockRegistration(ctx context.Context, fd int) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if err == nil || (err != unix.EWOULDBLOCK && err != unix.EINTR) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func registrationFromGit(ctx context.Context, worktree, name string) (domain.ProjectRegistration, error) {
	var registration domain.ProjectRegistration
	head, err := gitWTRunContext(ctx, worktree, "", nil, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
	if err != nil || !domain.ValidGitCommit(strings.TrimSuffix(string(head), "\n")) {
		if ctx.Err() != nil {
			return registration, ctx.Err()
		}
		return registration, fmt.Errorf("git repository has no commits yet: %s", worktree)
	}
	remote, err := gitWTRunContext(ctx, worktree, "", nil, "config", "--local", "--no-includes", "--null", "--get-all", "remote.origin.url")
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return registration, err
		}
	}
	origin, _, _ := bytes.Cut(remote, []byte{0})
	gitRemote, err := domain.PublicProjectRemote(string(origin))
	if err != nil {
		return registration, err
	}
	if name == "" {
		name = filepath.Base(worktree)
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	registration = domain.ProjectRegistration{ProjectID: "proj_" + hex.EncodeToString(nonce[:]),
		Name: name, GitRemote: gitRemote, InitialCommit: strings.TrimSuffix(string(head), "\n")}
	return registration, registration.Validate()
}

func readBinding(dir *os.File) (bindingDocument, error) {
	doc, _, err := readBindingDocument(dir)
	return doc, err
}

func readBindingDocument(dir *os.File) (bindingDocument, []byte, error) {
	var doc bindingDocument
	f, info, err := openReport(dir, BindingFile)
	if err != nil {
		return doc, nil, err
	}
	defer f.Close()
	body, err := readReport(f, maxBindingBytes)
	if err != nil {
		return doc, nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&doc) != nil || dec.Decode(new(any)) != io.EOF {
		return bindingDocument{}, nil, errors.New("invalid Git project binding")
	}
	if doc.Pending != nil && (doc.ProjectBinding != nil || info.Mode&0077 != 0 || int(info.Uid) != os.Geteuid() ||
		doc.Pending.ControlAddr == "" || !domain.ValidProjectID(doc.Pending.Request.ProjectID) || doc.Pending.Request.Validate() != nil) {
		return bindingDocument{}, nil, errors.New("invalid pending Git project binding")
	}
	return doc, body, nil
}

func finishBinding(dir *os.File, intent registrationIntent, found domain.Project) (domain.Project, error) {
	request := intent.Request
	if found.ID != request.ProjectID || found.Name != request.Name || found.GitRemote != request.GitRemote ||
		found.InitialCommit != request.InitialCommit || found.CreatedBy != "owner" || found.CreatedAt.IsZero() {
		return domain.Project{}, fmt.Errorf("control record does not match pending registration %s: %w", request.ProjectID, domain.KeyConflict)
	}
	doc := bindingDocument{ProjectBinding: &domain.ProjectBinding{ProjectID: found.ID, Name: found.Name,
		ControlAddr: intent.ControlAddr, InitialCommit: found.InitialCommit}}
	if err := writeBinding(dir, doc, &intent); err != nil {
		return domain.Project{}, fmt.Errorf("project %s registered but local binding failed: %w", found.ID, err)
	}
	return found, nil
}

func checkIntent(dir *os.File, expected registrationIntent) error {
	current, err := readBinding(dir)
	if err != nil {
		return err
	}
	if current.Pending == nil || *current.Pending != expected {
		return domain.Changed
	}
	return nil
}

func removeRejectedBinding(dir *os.File, expected registrationIntent) error {
	if err := checkIntent(dir, expected); err != nil {
		return err
	}
	if err := unix.Unlinkat(int(dir.Fd()), BindingFile, 0); err != nil {
		return err
	}
	return dir.Sync()
}

func writeBinding(dir *os.File, doc bindingDocument, expected *registrationIntent) error {
	content, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if len(content) >= maxBindingBytes {
		return errors.New("Git project binding exceeds the size limit")
	}
	fd := int(dir.Fd())
	// A crashed writer can leave a temporary file. Recovery uses the binding alone.
	var staged unix.Stat_t
	if err := unix.Fstatat(fd, bindingScratch, &staged, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		if staged.Mode&unix.S_IFMT != unix.S_IFREG || staged.Mode&0077 != 0 || staged.Nlink != 1 || int(staged.Uid) != os.Geteuid() {
			return domain.Denied
		}
		if err := unix.Unlinkat(fd, bindingScratch, 0); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	n, err := unix.Openat(fd, bindingScratch, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = unix.Unlinkat(fd, bindingScratch, 0)
		}
	}()
	f := os.NewFile(uintptr(n), bindingScratch)
	_, err = f.Write(append(content, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if expected == nil {
		err = renameExclusive(fd, bindingScratch, BindingFile)
	} else {
		if err := checkIntent(dir, *expected); err != nil {
			return err
		}
		err = unix.Renameat(fd, bindingScratch, fd, BindingFile)
	}
	if err != nil {
		return err
	}
	cleanup = false
	return dir.Sync()
}
