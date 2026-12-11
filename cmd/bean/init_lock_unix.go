//go:build linux || darwin

package main

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func syncProjectDir(dir *os.File) error { return dir.Sync() }

func lockProjectInit(path string) (*os.File, func(), error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	fd := int(dir.Fd())
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = dir.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, nil, errors.New("project initialization is already running")
		}
		return nil, nil, err
	}
	return dir, func() {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = dir.Close()
	}, nil
}
