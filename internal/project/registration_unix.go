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

// RepositoryBinding reads the same Git marker used by init. A false result
// without an error requires a reachable common directory with no marker.
func RepositoryBinding(ctx context.Context, dir string) (domain.ProjectBinding, bool, error) {
	var empty domain.ProjectBinding
	common, err := gitWTRunContext(ctx, dir, "", nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return empty, false, err
	}
	gitDir, err := filepath.EvalSymlinks(strings.TrimSuffix(string(common), "\n"))
	if err != nil {
		return empty, false, err
	}
	host, err := Open(gitDir)
	if err != nil {
		return empty, false, err
	}
	defer host.Close()
	doc, err := readBinding(host.root)
	if errors.Is(err, os.ErrNotExist) {
		return empty, false, nil
	}
	if err != nil {
		return empty, false, err
	}
	if doc.Pending != nil {
		return empty, false, errors.New("project registration is pending; retry bean init")
	}
	binding := doc.ProjectBinding
	if binding == nil || !domain.ValidProjectID(binding.ProjectID) || binding.ControlAddr == "" || !domain.ValidGitCommit(binding.InitialCommit) {
		return empty, false, errors.New("invalid Git project binding")
	}
	return *binding, true, nil
}

// RegisterRepository serializes linked-worktree initialization on their Git
// common directory and preserves the requested identity before contacting control.
func RegisterRepository(ctx context.Context, dir, name, controlAddr string, registry Registry) (domain.Project, error) {
	var zero domain.Project
	worktree, gitDir, err := repositoryBindingPaths(ctx, dir)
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
		_, port, splitErr := net.SplitHostPort(controlAddr)
		if n, err := strconv.ParseUint(port, 10, 16); splitErr != nil || err != nil || n == 0 {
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

// ReadRepositoryBinding resolves the same Git common directory as init and
// returns only a completed binding. It does not register or update anything.
func ReadRepositoryBinding(ctx context.Context, dir string) (domain.ProjectBinding, error) {
	var zero domain.ProjectBinding
	_, gitDir, err := repositoryBindingPaths(ctx, dir)
	if err != nil {
		return zero, err
	}
	host, err := Open(gitDir)
	if err != nil {
		return zero, err
	}
	defer host.Close()
	doc, err := readBinding(host.root)
	if errors.Is(err, os.ErrNotExist) {
		return zero, errors.New("git project is not registered; run bean init first")
	}
	if err != nil {
		return zero, err
	}
	if doc.Pending != nil {
		return zero, errors.New("git project registration is pending; retry bean init")
	}
	b := doc.ProjectBinding
	if b == nil || b.ControlAddr == "" || !domain.ValidProjectID(b.ProjectID) || !domain.ValidGitCommit(b.InitialCommit) {
		return zero, errors.New("invalid Git project binding")
	}
	return *b, nil
}

func repositoryBindingPaths(ctx context.Context, dir string) (worktree, gitDir string, err error) {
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
	worktree, err = filepath.EvalSymlinks(strings.TrimSuffix(string(top), "\n"))
	if err != nil {
		return "", "", err
	}
	common, err := gitWTRunContext(ctx, worktree, "", nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", "", err
	}
	gitDir, err = filepath.EvalSymlinks(strings.TrimSuffix(string(common), "\n"))
	if err != nil {
		return "", "", err
	}
	return worktree, gitDir, nil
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
	var doc bindingDocument
	f, info, err := openReport(dir, BindingFile)
	if err != nil {
		return doc, err
	}
	defer f.Close()
	body, err := readReport(f, maxBindingBytes)
	if err != nil {
		return doc, err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&doc) != nil || dec.Decode(new(any)) != io.EOF {
		return bindingDocument{}, errors.New("invalid Git project binding")
	}
	if doc.Pending != nil && (doc.ProjectBinding != nil || info.Mode&0077 != 0 || int(info.Uid) != os.Geteuid() ||
		doc.Pending.ControlAddr == "" || !domain.ValidProjectID(doc.Pending.Request.ProjectID) || doc.Pending.Request.Validate() != nil) {
		return bindingDocument{}, errors.New("invalid pending Git project binding")
	}
	return doc, nil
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
