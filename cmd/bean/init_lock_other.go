//go:build !linux && !darwin && !windows

package main

import (
	"errors"
	"os"
)

func syncProjectDir(dir *os.File) error { return dir.Sync() }

func lockProjectInit(_ string) (*os.File, func(), error) {
	return nil, nil, errors.New("project initialization requires Git directory locking on Linux or macOS")
}
