package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
)

const projectBindingFile = project.BindingFile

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
	proj, err := project.RegisterRepository(ctx, dir, nameOverride, c.Addr, c)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(proj)
}

const projectsUsage = "usage: bean projects [PROJECT_ID | --current [PATH]]"

func listOrGetProjects(ctx context.Context, c client.Client, args []string, out io.Writer) error {
	if len(args) >= 1 && args[0] == "--current" {
		dir := "."
		switch len(args) {
		case 1:
		case 2:
			dir = args[1]
		default:
			return errors.New(projectsUsage)
		}
		_, binding, err := project.ReadRepositoryBinding(ctx, dir)
		if err != nil {
			switch {
			case errors.Is(err, domain.Missing):
				return errors.New("git project is not registered; run bean init first")
			case errors.Is(err, domain.Pending):
				return errors.New("git project registration is pending; retry bean init")
			case errors.Is(err, domain.Invalid):
				return errors.New("not a git repository")
			case errors.Is(err, domain.BadArtifact):
				return errors.New("invalid Git project binding")
			default:
				return err
			}
		}
		// Never route the user's token to an address taken from a local file.
		if binding.ControlAddr != c.Addr {
			return errors.New("Git project binding does not match BEAN_ADDR")
		}
		proj, err := c.Project(ctx, binding.ProjectID)
		if err != nil {
			return err
		}
		if proj.InitialCommit != binding.InitialCommit {
			return errors.New("control record does not match the Git project binding")
		}
		return json.NewEncoder(out).Encode(proj)
	}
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
		return errors.New(projectsUsage)
	}
}
