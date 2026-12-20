package workspace

import (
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
		if len(a.Args) != 0 || a.ModelFlag != "" {
			return fmt.Errorf("%s: args and model_flag are available only for command adapters", name)
		}
	case "command":
		if strings.TrimSpace(a.Command) == "" {
			return fmt.Errorf("%s: configure the executable", name)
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
