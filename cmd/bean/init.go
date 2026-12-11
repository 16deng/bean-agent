package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

const projectBindingFile = "bean-project.json"

type pendingProjectInit struct {
	Binding       domain.ProjectBinding `json:"binding"`
	GitRemoteHash string                `json:"git_remote_sha256"`
}

type projectInitMarker struct {
	Pending *pendingProjectInit `json:"pending"`
}

func initProject(ctx context.Context, c client.Client, args []string, out io.Writer) error {
	var nameOverride, dir string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--name":
			if i+1 >= len(args) {
				return errors.New("usage: bean init [--name NAME] [PATH]")
			}
			i++
			nameOverride = args[i]
		default:
			if strings.HasPrefix(args[i], "-") || dir != "" {
				return errors.New("usage: bean init [--name NAME] [PATH]")
			}
			dir = args[i]
		}
	}
	if dir == "" {
		dir = "."
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	toplevel, err := gitOutput(ctx, absDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("not a git repository: %s", absDir)
	}
	commit, err := gitOutput(ctx, absDir, "rev-parse", "--verify", "HEAD")
	if err != nil || !domain.ValidGitCommit(commit) {
		return fmt.Errorf("git repository has no commits yet: %s", toplevel)
	}
	commonDir, err := gitOutput(ctx, absDir, "rev-parse", "--git-common-dir")
	if err != nil {
		return fmt.Errorf("could not locate git common directory: %w", err)
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Clean(filepath.Join(absDir, commonDir))
	}
	gitDir, unlock, err := lockProjectInit(commonDir)
	if err != nil {
		return err
	}
	defer unlock()

	bindingPath := filepath.Join(commonDir, projectBindingFile)
	pending, err := readProjectInit(bindingPath)
	if err != nil {
		return err
	}
	rawRemote, err := gitOutput(ctx, absDir, "config", "--local", "--no-includes", "--get", "remote.origin.url")
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
		return errors.New("could not read Git origin")
	}
	remote, err := domain.ProjectRemote(rawRemote)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(nameOverride)
	fresh := pending == nil
	if fresh {
		if name == "" {
			name = filepath.Base(toplevel)
		}
		pending = &pendingProjectInit{
			Binding: domain.ProjectBinding{
				ProjectID:     domain.NewProjectID(),
				Name:          name,
				ControlAddr:   c.Addr,
				InitialCommit: commit,
			},
			GitRemoteHash: domain.Hash([]byte(remote)),
		}
	} else if pending.Binding.ControlAddr != c.Addr ||
		(pending.GitRemoteHash != domain.Hash([]byte(remote)) && pending.GitRemoteHash != domain.Hash([]byte(rawRemote))) ||
		(name != "" && pending.Binding.Name != name) {
		return errors.New("resume project initialization with its original control address, Git remote and name")
	}

	reg := domain.ProjectRegistration{
		ProjectID:     pending.Binding.ProjectID,
		Name:          pending.Binding.Name,
		GitRemote:     remote,
		InitialCommit: pending.Binding.InitialCommit,
	}
	if reg.ProjectID == "" || reg.Validate() != nil {
		return domain.Invalid
	}
	if fresh {
		// Record the identity before any request can commit on the server.
		// Only the digest of the Git remote is saved in the pending marker.
		if err := writeProjectMarker(gitDir, bindingPath, projectInitMarker{Pending: pending}, true); err != nil {
			return fmt.Errorf("save pending project registration: %w", err)
		}
	}

	proj, err := c.RegisterProject(ctx, reg)
	if err != nil {
		switch {
		case errors.Is(err, domain.Denied), errors.Is(err, domain.Invalid), errors.Is(err, domain.Fault("unauthenticated")):
			if fresh {
				if cleanupErr := os.Remove(bindingPath); cleanupErr != nil {
					return errors.Join(err, cleanupErr)
				}
				if cleanupErr := syncProjectDir(gitDir); cleanupErr != nil {
					return errors.Join(err, cleanupErr)
				}
			}
			return err
		case errors.Is(err, domain.KeyConflict):
			return err
		default:
			return fmt.Errorf("project registration pending, rerun bean init to recover it: %w", err)
		}
	}
	if err := writeProjectMarker(gitDir, bindingPath, pending.Binding, false); err != nil {
		return fmt.Errorf("save project binding, check it or rerun bean init: %w", err)
	}
	return json.NewEncoder(out).Encode(proj)
}

func readProjectInit(path string) (*pendingProjectInit, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("project binding %s is not a regular file", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var marker projectInitMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		return nil, fmt.Errorf("invalid project binding %s: %w", path, err)
	}
	if marker.Pending == nil {
		return nil, fmt.Errorf("project already initialized (%s exists)", path)
	}
	return marker.Pending, nil
}

func writeProjectMarker(dir *os.File, path string, value any, create bool) error {
	f, err := os.CreateTemp(dir.Name(), ".bean-project-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := errors.Join(enc.Encode(value), f.Sync(), f.Close()); err != nil {
		return err
	}
	if create {
		err = os.Link(f.Name(), path)
	} else {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return err
	}
	return syncProjectDir(dir)
}

func listOrGetProjects(ctx context.Context, c client.Client, args []string, out io.Writer) error {
	switch len(args) {
	case 0:
		projects, err := c.ListProjects(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"projects": projects})
	case 1:
		proj, err := c.Project(ctx, args[0])
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(proj)
	default:
		return errors.New("usage: bean projects [PROJECT_ID]")
	}
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	git := "/usr/bin/git"
	if runtime.GOOS == "windows" {
		git = "git"
	}
	cmd := exec.CommandContext(ctx, git, append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0"}
	data, err := cmd.Output()
	return strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"), err
}
