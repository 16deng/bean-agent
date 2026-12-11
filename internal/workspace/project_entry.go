package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

func outsideRepository(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && (relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)))
}

// Name the private store after the canonical checkout, including for linked worktrees.
func defaultProjectDir(root string, create bool) (string, error) {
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
	return filepath.Join(parent, domain.Hash([]byte(root))), nil
}

func currentProjectStore(ctx context.Context, dir string) (Store, error) {
	root, err := repository(ctx, ".")
	if err != nil {
		return Store{}, fmt.Errorf("open bean in a Git working tree: %w", err)
	}
	explicit := dir != ""
	if !explicit {
		dir, err = defaultProjectDir(root, false)
	}
	var s Store
	if err == nil {
		s, err = openStore(dir)
	}
	if err != nil {
		if !explicit && errors.Is(err, os.ErrNotExist) {
			return Store{}, errors.New("initialize this project with bean workspace init . /path/to/config.json, or set BEAN_WORKSPACE to its existing private state directory")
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
	if state.Repository != root {
		return Store{}, errors.New("workspace belongs to a different Git working tree; check BEAN_WORKSPACE and the current directory")
	}
	return s, nil
}
