//go:build linux

package mux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

// Preflight in a private repository. The caller invokes the returned function
// only after matching the acceptance receipt to the preview.
func prepareWorkflowBranch(ctx context.Context, repo workflowRepo, plan domain.WorkflowPlan, d domain.WorkflowDelivery) (func(domain.WorkflowAcceptanceReceipt) (DeliveryReceipt, error), error) {
	issue, ok := workflowDeliveryIssue(plan, d)
	if !ok || len(issue.DependsOn) != 0 {
		return nil, errors.New("branch delivery requires a matching Issue without upstream dependencies")
	}
	if repo.binding.ProjectID != plan.ProjectID {
		return nil, domain.Changed
	}
	patch, err := project.CombineWorkflowPatches(ctx, repo.root, d.BaseCommit, []project.WorkflowPatchInput{{
		Text: d.PatchText, SHA256: d.PatchSHA, WritePaths: issue.WritePaths,
	}})
	if err != nil {
		return nil, fmt.Errorf("verify patch against frozen base and Issue scope: %w", err)
	}
	return func(r domain.WorkflowAcceptanceReceipt) (DeliveryReceipt, error) {
		if err := r.Validate(d.ProjectID, d.DeliveryID, d.DeliveryDigest); err != nil {
			return DeliveryReceipt{}, err
		}
		result := DeliveryReceipt{PlanID: plan.Digest, TaskID: d.IssueID, Mode: DeliveryNoChanges, At: r.AcceptedAt}
		if patch.Text == "" {
			return result, nil
		}
		branch := "bean/workflow/" + domain.Hash([]byte(d.ProjectID+"\x00"+d.DeliveryID+"\x00"+d.DeliveryDigest))
		err := project.WithGitWorktreeRegistration(ctx, repo.common, func() error {
			current, err := workflowBranchRepository(ctx, repo.root)
			if err != nil || current.binding != repo.binding || !os.SameFile(current.worktree, repo.worktree) {
				return domain.Changed
			}
			gitDir, err := os.Open(current.common)
			if err != nil {
				return err
			}
			defer gitDir.Close()
			if info, err := gitDir.Stat(); err != nil || !os.SameFile(info, repo.gitDir) {
				return domain.Changed
			}
			return saveWorkflowBranch(ctx, gitDir, branch, d.BaseCommit, patch.Text, r)
		})
		if err != nil {
			return DeliveryReceipt{}, fmt.Errorf("save Git branch %s: %w", branch, err)
		}
		result.Mode, result.Branch = DeliveryBranch, branch
		return result, nil
	}, nil
}

type workflowRepo struct {
	binding          domain.ProjectBinding
	root, common     string
	worktree, gitDir os.FileInfo
}

func workflowBranchRepository(ctx context.Context, dir string) (repo workflowRepo, err error) {
	git := workflowGit{ctx: ctx, dir: dir}
	if repo.root, err = git.run("", "rev-parse", "--show-toplevel"); err != nil {
		return repo, err
	}
	git.dir = repo.root
	if repo.binding, err = project.ReadRepositoryBinding(ctx, repo.root); err != nil {
		return repo, err
	}
	if repo.common, err = git.run("", "rev-parse", "--path-format=absolute", "--git-common-dir"); err != nil {
		return repo, err
	}
	if repo.worktree, err = os.Stat(repo.root); err != nil {
		return repo, err
	}
	repo.gitDir, err = os.Stat(repo.common)
	return repo, err
}

// The private bare repository owns the index and configuration. Only the
// pinned common directory's object store and the single new ref are writable.
func saveWorkflowBranch(ctx context.Context, gitDir *os.File, branch, base, patch string, r domain.WorkflowAcceptanceReceipt) error {
	scratch, err := os.MkdirTemp("", "bean-workflow-branch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	format := "sha1"
	if len(base) == 64 {
		format = "sha256"
	}
	git := workflowGit{ctx: ctx, dir: scratch, gitDir: gitDir}
	if _, err := git.run("", "init", "--bare", "--template=", "--object-format="+format, "."); err != nil {
		return err
	}
	// Use the original receipt time and fixed identity so a replay recomputes
	// exactly the same commit, even with different user Git settings.
	date := r.AcceptedAt.UTC().Format(time.RFC3339)
	git.env = []string{"GIT_OBJECT_DIRECTORY=/proc/self/fd/3/objects", "GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}
	if _, err := git.run("", "read-tree", base); err != nil {
		return err
	}
	if _, err := git.run(patch, "apply", "--cached", "--whitespace=nowarn", "-p1", "-"); err != nil {
		return err
	}
	tree, err := git.run("", "write-tree")
	if err != nil {
		return err
	}
	commit, err := git.run("", "commit-tree", "--no-gpg-sign", tree, "-p", base, "-m", "BeanAgent delivery "+r.DeliveryID+"\n\nSHA-256 "+r.DeliveryDigest)
	if err != nil {
		return err
	}
	git.env = []string{"GIT_DIR=/proc/self/fd/3"}
	ref := "refs/heads/" + branch
	// An absent old OID alone does not protect a dangling symbolic ref or
	// an unborn branch in a linked worktree.
	var exit *exec.ExitError
	if _, err := git.run("", "symbolic-ref", "--quiet", ref); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return errors.New("cannot establish a direct branch ref")
	}
	trees, err := git.run("", "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	if !strings.Contains(trees, "\x00branch "+ref+"\x00") {
		if _, err := git.run("", "update-ref", "--no-deref", ref, commit, ""); err == nil {
			return nil
		}
	}
	if existing, err := git.run("", "show-ref", "--hash", "--verify", ref); err != nil || existing != commit {
		return errors.New("could not create the branch or verify an identical prior delivery")
	}
	return nil
}

type workflowGit struct {
	ctx    context.Context
	dir    string
	gitDir *os.File
	env    []string
}

func (g workflowGit) run(input string, args ...string) (string, error) {
	flags := []string{"--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "protocol.allow=never",
		"-c", "user.name=BeanAgent", "-c", "user.email=bean@local.invalid"}
	cmd := exec.CommandContext(g.ctx, "/usr/bin/git", append(flags, args...)...)
	cmd.Dir, cmd.Stdin = g.dir, strings.NewReader(input)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL="}, g.env...)
	if g.gitDir != nil {
		cmd.ExtraFiles = []*os.File{g.gitDir}
	}
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}
