package main

import (
	"errors"
	"io"
	"os"

	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/terminal"
)

func managedTerminalService(host *project.Host) (io.Closer, error) {
	socket, program := os.Getenv("BEAN_TERMINAL_SOCKET"), os.Getenv("BEAN_TERMINAL_PROGRAM")
	if socket == "" && program == "" {
		return nil, nil
	}
	if host == nil || socket == "" || program == "" {
		return nil, errors.New("set BEAN_PROJECT_ROOT, BEAN_TERMINAL_SOCKET and BEAN_TERMINAL_PROGRAM for the managed terminal")
	}
	return terminal.ServeManaged(socket, program, host.TerminalDirectory(), os.Getenv("BEAN_OWNER_TOKEN"))
}
