//go:build !linux && !darwin

package main

import (
	"errors"
	"os"
)

func lockProjectInit(_ *os.File) (func(), error) {
	return nil, errors.New("project initialization requires Git directory locking on Linux or macOS")
}
