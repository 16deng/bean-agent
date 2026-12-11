//go:build !linux && !darwin && !windows

package main

import (
	"errors"
	"os"
)

func syncProjectDir(dir *os.File) error { return dir.Sync() }

func lockProjectInit(_ *os.File) (func(), error) {
	return nil, errors.New("project initialization locking is unavailable on this platform")
}
