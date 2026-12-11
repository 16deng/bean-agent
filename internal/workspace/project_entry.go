package workspace

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

var errProjectNotInitialized = errors.New("initialize this project with bean workspace init . /path/to/config.json, or set BEAN_WORKSPACE to its existing private state directory")

func outsideRepository(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && (relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)))
}

func commonGitDir(ctx context.Context, root string) (string, error) {
	out, err := git(ctx, root, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(strings.TrimSuffix(string(out), "\n"))
}

// Publish one complete identifier shared by all linked worktrees. A fresh clone
// at a previously used path has its own Git metadata and starts unbound.
func projectID(dir string, create bool) (string, error) {
	marker := filepath.Join(dir, "bean-project-id")
	info, err := os.Lstat(marker)
	if create && errors.Is(err, os.ErrNotExist) {
		f, err := os.CreateTemp(dir, ".bean-id-*")
		if err != nil {
			return "", err
		}
		defer os.Remove(f.Name())
		var nonce [32]byte
		rand.Read(nonce[:])
		_, err = f.Write(nonce[:])
		if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
			return "", err
		}
		if err = os.Link(f.Name(), marker); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		info, err = os.Lstat(marker)
		if err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() != 32 {
		return "", errors.New("invalid BeanAgent project identifier in Git metadata")
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		return "", err
	}
	if len(data) != 32 {
		return "", errors.New("BeanAgent project identifier changed while opening the project")
	}
	return domain.Hash(data), nil
}

func defaultProjectDir(root, id string, create bool) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(home) {
		return "", errors.New("the user home directory must be absolute")
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return "", err
	}
	parent := filepath.Join(home, ".bean-projects")
	if !outsideRepository(root, parent) {
		return "", errors.New("choose a private --state directory outside the repository")
	}
	if create {
		if err := os.Mkdir(parent, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	info, err := os.Lstat(parent)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("~/.bean-projects must be a private directory")
	}
	return filepath.Join(parent, id), nil
}

func currentProjectStore(ctx context.Context, dir string) (Store, error) {
	root, err := repository(ctx, ".")
	if err != nil {
		return Store{}, fmt.Errorf("open bean in a Git working tree: %w", err)
	}
	common, err := commonGitDir(ctx, root)
	if err != nil {
		return Store{}, err
	}
	explicit := dir != ""
	var id string
	if !explicit {
		id, err = projectID(common, false)
		if err == nil {
			dir, err = defaultProjectDir(root, id, false)
		}
	}
	var s Store
	if err == nil {
		s, err = openStore(dir)
	}
	if err != nil {
		if !explicit && errors.Is(err, os.ErrNotExist) {
			return Store{}, errProjectNotInitialized
		}
		return Store{}, err
	}
	if !outsideRepository(root, s.Dir) {
		return Store{}, errors.New("the project state must be outside the repository")
	}
	state, err := s.read()
	if err != nil {
		return Store{}, err
	}
	if state.ProjectID == "" {
		return Store{}, errors.New("legacy workspace has no project identity: from its original execution worktree run bean workspace --state DIR bind-project")
	}
	if state.Repository != root {
		// The discussion is shared. Jobs keep using the configured worktree,
		// so also check that it still belongs to this repository.
		boundRoot, err := repository(ctx, state.Repository)
		if err != nil || boundRoot != state.Repository {
			return Store{}, errors.New("the project's configured execution worktree is unavailable")
		}
		boundCommon, err := commonGitDir(ctx, boundRoot)
		if err != nil || boundCommon != common {
			return Store{}, errors.New("workspace belongs to a different Git repository; check BEAN_WORKSPACE and the current directory")
		}
	}
	if explicit {
		id, err = projectID(common, false)
		if err != nil {
			return Store{}, fmt.Errorf("verify workspace project identity: %w", err)
		}
	}
	if state.ProjectID != id {
		return Store{}, errors.New("workspace belongs to a different Git repository")
	}
	return s, nil
}

func (s State) verifyExecutionProject(ctx context.Context) error {
	if s.ProjectID == "" {
		return nil
	}
	root, err := repository(ctx, s.Repository)
	if err != nil || root != s.Repository {
		return errors.New("the project's configured execution worktree is unavailable")
	}
	common, err := commonGitDir(ctx, root)
	if err != nil {
		return err
	}
	id, err := projectID(common, false)
	if err != nil || id != s.ProjectID {
		return errors.New("workspace execution path belongs to a different Git repository; restore the original execution worktree")
	}
	return nil
}

func (s Store) verifyExecutionProject(ctx context.Context) error {
	state, err := s.read()
	if err != nil {
		return err
	}
	return state.verifyExecutionProject(ctx)
}

// Old stores recorded only an execution path. Selecting the original checkout
// here explicitly authorizes the one-time binding; navigation never makes it.
func (s Store) bindProject(ctx context.Context) error {
	root, err := repository(ctx, ".")
	if err != nil {
		return err
	}
	return s.update(func(state *State) error {
		if state.Repository != root || !outsideRepository(root, s.Dir) {
			return errors.New("run bind-project from the workspace's original execution worktree with its private state directory")
		}
		common, err := commonGitDir(ctx, root)
		if err != nil {
			return err
		}
		id, err := projectID(common, state.ProjectID == "")
		if err != nil {
			return err
		}
		if state.ProjectID != "" && state.ProjectID != id {
			return errors.New("workspace already belongs to a different Git repository")
		}
		state.ProjectID = id
		return nil
	})
}
