//go:build !linux

package mux

import (
	"errors"
	"io"
	"os"
)

func Command(_ []string, _ *os.File, _, _ io.Writer) error {
	return errors.New("bean mux currently requires Linux")
}
