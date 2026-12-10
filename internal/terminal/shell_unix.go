//go:build linux || darwin

// Package terminal provides explicit human foreground operations. It never sends
// task text or model output as terminal input.
package terminal

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/term"
)

func Shell() error {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return fmt.Errorf("bean shell requires a foreground terminal")
	}
	// Replacing the foreground process preserves normal terminal input,
	// Ctrl-C handling and the exit status of the interactive shell.
	const shell = "/bin/sh"
	return syscall.Exec(shell, []string{shell, "-i"}, os.Environ())
}
