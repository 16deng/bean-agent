//go:build linux || darwin

package workspace

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/project"
)

func TestWorkspaceWorktreeRegistrationAcrossProcesses(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	repo, parent := t.TempDir(), t.TempDir()
	runGit := func(args ...string) []byte {
		t.Helper()
		out, err := git(ctx, repo, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	runGit("init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "source.txt"), []byte("fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit("add", "source.txt")
	runGit("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "Fixture base")
	base, err := head(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	runGit("worktree", "add", "--detach", "--no-checkout", "--", linked, base)
	before := runGit("worktree", "list", "--porcelain", "-z")
	common, err := commonGitDir(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	newChild := func(checkout, mode string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, program, "-test.run=^TestWorkspaceWorktreeRegistrationChild$")
		cmd.Env = append(os.Environ(), "BEAN_TEST_WORKTREE_CHILD="+mode, "BEAN_TEST_WORKTREE_REPO="+checkout,
			"BEAN_TEST_WORKTREE_PARENT="+parent, "BEAN_TEST_WORKTREE_BASE="+base)
		return cmd
	}
	// The main checkout holds the repository lock while a child tries to add
	// through a linked checkout. The child must honor cancellation while waiting.
	if err := project.WithGitWorktreeRegistration(ctx, common, func() error {
		out, err := newChild(linked, "blocked").CombinedOutput()
		if err != nil {
			return fmt.Errorf("linked checkout did not wait for its common Git directory: %w: %s", err, out)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	type child struct {
		cmd     *exec.Cmd
		release io.WriteCloser
		ready   *bufio.Reader
		stderr  bytes.Buffer
	}
	children := make([]child, 12)
	defer func() {
		cancel()
		for i := range children {
			if c := &children[i]; c.cmd != nil && c.cmd.Process != nil && c.cmd.ProcessState == nil {
				_ = c.release.Close()
				_ = c.cmd.Wait()
			}
		}
	}()
	for i := range children {
		c := &children[i]
		checkout := repo
		if i%2 == 1 {
			checkout = linked
		}
		c.cmd = newChild(checkout, "concurrent")
		c.cmd.Stderr = &c.stderr
		c.release, err = c.cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := c.cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		c.ready = bufio.NewReader(stdout)
		if err := c.cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	// Every worktree must be registered and materialized while the other jobs
	// remain alive. This would deadlock if the lock covered the worktree use.
	for i := range children {
		c := &children[i]
		line, err := c.ready.ReadString('\n')
		if err != nil || line != "ready\n" {
			_ = c.release.Close()
			exit := c.cmd.Wait()
			t.Fatalf("worktree %d did not become ready: %q (%v, %v): %s", i, line, err, exit, &c.stderr)
		}
	}
	for i := range children {
		if err := children[i].release.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for i := range children {
		c := &children[i]
		if err := c.cmd.Wait(); err != nil {
			t.Fatalf("worktree process %d: %v: %s", i, err, &c.stderr)
		}
	}
	if after := runGit("worktree", "list", "--porcelain", "-z"); !bytes.Equal(before, after) {
		t.Fatalf("concurrent adds and removals left unexpected worktrees: %q", after)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Fatalf("concurrent workers retained scratch entries: %v (%v)", entries, err)
	}
}

func TestWorkspaceWorktreeRegistrationChild(t *testing.T) {
	mode := os.Getenv("BEAN_TEST_WORKTREE_CHILD")
	if mode == "" {
		return
	}
	ctx := t.Context()
	if mode == "blocked" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Second)
		defer cancel()
	}
	tree, err := makeTree(ctx, os.Getenv("BEAN_TEST_WORKTREE_REPO"), os.Getenv("BEAN_TEST_WORKTREE_PARENT"), os.Getenv("BEAN_TEST_WORKTREE_BASE"))
	if tree != nil {
		defer tree.close()
	}
	if mode == "blocked" {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("worktree registration returned %v, want a canceled lock wait", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if contents, err := tree.root.ReadFile("source.txt"); err != nil || string(contents) != "fixture\n" {
		t.Fatalf("materialized worktree file = %q (%v)", contents, err)
	}
	fmt.Fprintln(os.Stdout, "ready")
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}
