package workspace

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var modelFlagPattern = regexp.MustCompile(`^--[A-Za-z][A-Za-z0-9_-]*$`)

func (a Agent) validate(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("invalid Agent name %q", name)
	}
	switch a.Kind {
	case "codex", "claude":
		if len(a.Args) != 0 || a.ModelFlag != "" || a.Protocol != "" {
			return fmt.Errorf("%s: args, model_flag, and protocol are available only for command adapters", name)
		}
	case "command":
		if strings.TrimSpace(a.Command) == "" {
			return fmt.Errorf("%s: configure the executable", name)
		}
		switch a.Protocol {
		case "", "json", "ndjson":
		default:
			return fmt.Errorf("%s: unknown command protocol %q", name, a.Protocol)
		}
	default:
		return fmt.Errorf("%s: unknown Agent kind %q", name, a.Kind)
	}
	if a.ModelFlag != "" {
		if !modelFlagPattern.MatchString(a.ModelFlag) || !validModel(a.Model) {
			return fmt.Errorf("%s: invalid model_flag or model identifier", name)
		}
		for _, arg := range a.Args {
			flag, _, _ := strings.Cut(arg, "=")
			if arg == "--" || flag == a.ModelFlag || flag == a.ModelFlag[1:] {
				return fmt.Errorf("%s: args conflict with model_flag", name)
			}
		}
	}
	if len(a.ModelsArgv) != 0 {
		if strings.TrimSpace(a.ModelsArgv[0]) == "" {
			return fmt.Errorf("%s: models_argv needs an executable", name)
		}
		for _, arg := range a.ModelsArgv {
			if strings.ContainsRune(arg, 0) {
				return fmt.Errorf("%s: models_argv contains a NUL byte", name)
			}
		}
	}
	return nil
}

func validModel(model string) bool {
	return len(model) <= 512 && utf8.ValidString(model) && strings.TrimSpace(model) == model &&
		!strings.HasPrefix(model, "-") && !strings.ContainsFunc(model, unicode.IsControl)
}

func (a Agent) commandArgs() []string {
	if a.ModelFlag == "" || a.Model == "" {
		return a.Args
	}
	return slices.Concat(a.Args, []string{a.ModelFlag, a.Model})
}

func (s Store) setAgent(name string, agent Agent) error {
	if err := agent.validate(name); err != nil {
		return err
	}
	return s.update(func(st *State) error {
		st.Config.Agents[name] = agent
		return nil
	})
}

func (s Store) useModel(name, model string) error {
	if !validModel(model) {
		return errors.New("invalid model identifier")
	}
	return s.update(func(st *State) error {
		agent, ok := st.Config.Agents[name]
		if !ok {
			return fmt.Errorf("unknown Agent %q", name)
		}
		if agent.Kind == "command" && agent.ModelFlag == "" {
			return fmt.Errorf("%s: configure model_flag to select a model for this adapter", name)
		}
		agent.Model = model
		st.Config.Agents[name] = agent
		return nil
	})
}

func (s Store) models(ctx context.Context, name string) (string, error) {
	state, err := s.read()
	if err != nil {
		return "", err
	}
	agent, ok := state.Config.Agents[name]
	if !ok {
		return "", fmt.Errorf("unknown Agent %q", name)
	}
	h, err := newHarness(agent)
	if err != nil {
		return "", err
	}
	catalog, err := h.ListModels(ctx)
	if err != nil {
		return "", fmt.Errorf("query models for %s: %w", name, err)
	}
	return catalog, nil
}
