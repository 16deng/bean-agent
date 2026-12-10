//go:build linux || darwin

// Package terminal provides explicit human foreground operations. It never sends
// task text or model output as terminal input.
package terminal

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func Shell() error {
	if err := requireForegroundTTY(); err != nil {
		return err
	}
	// Replacing the foreground process preserves normal terminal input,
	// Ctrl-C handling and the exit status of the interactive shell.
	const shell = "/bin/sh"
	return syscall.Exec(shell, []string{shell, "-i"}, os.Environ())
}

func requireForegroundTTY() error {
	group := unix.Getpgrp()
	for _, file := range []*os.File{os.Stdin, os.Stdout} {
		fd := int(file.Fd())
		if !term.IsTerminal(fd) {
			return fmt.Errorf("bean shell requires a foreground terminal")
		}
		foreground, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		if err != nil || group != foreground {
			return fmt.Errorf("bean shell requires a foreground terminal")
		}
	}
	return nil
}
