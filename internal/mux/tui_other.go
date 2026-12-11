//go:build !linux

package mux

import (
	"errors"
	"os"
)

func run(input, output *os.File, argv []string) error {
	return errors.New("bean mux requires Linux (including WSL)")
}
