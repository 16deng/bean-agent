//go:build !linux && !darwin

package main

import (
	"errors"
	"os"
)

func lockProjectInit(_ string) (*os.File, func(), error) {
	return nil, nil, errors.New("project initialization requires Git directory locking on Linux or macOS")
}
