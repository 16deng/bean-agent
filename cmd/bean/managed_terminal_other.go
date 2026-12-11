//go:build !linux

package main

import (
	"errors"
	"io"
	"os"

	"github.com/16deng/bean-agent/internal/project"
)

func managedTerminalService(_ *project.Host) (io.Closer, error) {
	if os.Getenv("BEAN_TERMINAL_SOCKET") != "" || os.Getenv("BEAN_TERMINAL_PROGRAM") != "" {
		return nil, errors.New("bean terminal is available on Linux")
	}
	return nil, nil
}
