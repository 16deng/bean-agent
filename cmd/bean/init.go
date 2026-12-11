package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

const projectBindingFile = "bean-project.json"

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
	bindingPath := filepath.Join(commonDir, projectBindingFile)
	if _, err := os.Stat(bindingPath); err == nil {
		return fmt.Errorf("project already initialized (%s exists)", bindingPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	name := strings.TrimSpace(nameOverride)
	if name == "" {
		name = filepath.Base(toplevel)
	}
	remote, _ := gitOutput(ctx, absDir, "config", "--get", "remote.origin.url")

	reg := domain.ProjectRegistration{
		Name:          name,
		GitRemote:     strings.TrimSpace(remote),
		InitialCommit: commit,
	}
	if err := reg.Validate(); err != nil {
		return err
	}

	proj, err := c.RegisterProject(ctx, reg)
	if err != nil {
		return err
	}
	binding := domain.ProjectBinding{
		ProjectID:     proj.ID,
		Name:          proj.Name,
		ControlAddr:   c.Addr,
		InitialCommit: proj.InitialCommit,
	}
	raw, err := json.MarshalIndent(binding, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	f, err := os.OpenFile(bindingPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("write project binding %s: %w", bindingPath, err)
	}
	_, writeErr := f.Write(raw)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return json.NewEncoder(out).Encode(proj)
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
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
