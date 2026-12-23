// Command bean is the lightweight, zero-PostgreSQL local client.
package main

import (
	"errors"
	"fmt"
	"os"
	"runtime/debug"
)

const usage = `bean - lightweight BeanAgent terminal client

Usage:
  bean                     enter the native terminal (internal/mux)
  bean mux [args...]       run mux subcommands (daemon/attach/ls/harness/skill/...)
  bean login --server URL --token TOKEN [--prefix-key ctrl+a] [--vault DIR]
  bean doctor              show detected claude/codex CLIs and local profile
  bean qbase ...           optional qbase vault inspection/import/export
  bean brain sync          sync active memory cards with the central Brain
  bean ctl ...             low-level debugging commands (raw control API access)
  bean version             print version information`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return runMux(nil)
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprintln(os.Stdout, usage)
		return nil
	case "version", "--version":
		if len(args) != 1 {
			return errors.New("usage: bean version")
		}
		info, _ := debug.ReadBuildInfo()
		version, revision, tree := "unavailable", "unavailable", "unknown"
		if info != nil {
			if info.Main.Version != "" {
				version = info.Main.Version
			}
			for _, setting := range info.Settings {
				switch setting.Key {
				case "vcs.revision":
					if setting.Value != "" {
						revision = setting.Value
					}
				case "vcs.modified":
					if setting.Value == "true" {
						tree = "dirty"
					} else if setting.Value == "false" {
						tree = "clean"
					}
				}
			}
		}
		_, err := fmt.Fprintf(os.Stdout, "bean module version: %s\nVCS revision: %s\nVCS working tree: %s\n", version, revision, tree)
		return err
	case "login":
		return runLogin(args[1:], os.Stdout)
	case "doctor":
		return runDoctor(args[1:], os.Stdout)
	case "mux":
		return runMux(args[1:])
	case "qbase":
		return runQBase(args[1:], os.Stdout, clientFromProfile)
	case "brain":
		return runBrain(args[1:], os.Stdout)
	case "ctl":
		return runCtl(args[1:], os.Stdin, os.Stdout)
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
}
