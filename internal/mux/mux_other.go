//go:build !linux

package mux

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/16deng/bean-agent/internal/client"
)

// AttachWorkerSession is unavailable outside Linux because worker PTY hosts
// require Unix sockets and termios.
func AttachWorkerSession(_ string, _, _ *os.File) error {
	return errors.New("bean-worker attach currently requires Linux")
}

func Command(args []string, _ *os.File, output, _ io.Writer) error {
	if len(args) > 0 && args[0] == "skill" {
		if output != nil {
			_, err := fmt.Fprint(output, SkillPrompt())
			return err
		}
		return nil
	}
	return errors.New("bean mux currently requires Linux")
}

func CommandWithControl(args []string, input *os.File, output, diagnostics io.Writer, _ func() (client.Client, error)) error {
	return Command(args, input, output, diagnostics)
}

// DiscoveredCLI describes an agent CLI or shell found on PATH.
type DiscoveredCLI struct {
	ID    string
	Label string
	Path  string
	Args  []string
	Env   []string
}

// DiscoverCLIs scans PATH for known agent CLIs plus the user's default shell.
func DiscoverCLIs() []DiscoveredCLI {
	return DiscoverCLIsWithRegistry(NewHarnessRegistry())
}

// DiscoverCLIsWithRegistry scans PATH for all registered harnesses plus the user's default shell.
func DiscoverCLIsWithRegistry(reg *HarnessRegistry) []DiscoveredCLI {
	if reg == nil {
		reg = NewHarnessRegistry()
	}
	var found []DiscoveredCLI
	for _, item := range reg.Discover(exec.LookPath) {
		if !item.Installed {
			continue
		}
		var args []string
		args = append(args, item.Profile.Args...)
		if item.Profile.DefaultModel != "" && item.Profile.ModelFlag != "" {
			args = append(args, item.Profile.ModelFlag, item.Profile.DefaultModel)
		}
		found = append(found, DiscoveredCLI{
			ID:    item.Profile.ID,
			Label: item.Profile.DisplayLabel(),
			Path:  item.ResolvedPath,
			Args:  args,
			Env:   sortedEnvList(item.Profile.Env),
		})
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		if info, err := exec.LookPath("sh"); err == nil {
			shell = info
		}
	}
	if shell != "" {
		found = append(found, DiscoveredCLI{ID: "shell", Label: filepath.Base(shell), Path: shell})
	}
	return found
}
