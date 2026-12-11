//go:build linux || darwin

package workspace

import (
	"os"

	"golang.org/x/sys/unix"
)

func lock(path string, nonblocking bool) (func(), error) {
	file, err := lockFile(path, nonblocking)
	if err != nil {
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

func lockFile(path string, nonblocking bool) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, fileMode)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	how := unix.LOCK_EX
	if nonblocking {
		how |= unix.LOCK_NB
	}
	if err = unix.Flock(fd, how); err != nil {
		_ = file.Close()
		if err == unix.EWOULDBLOCK {
			return nil, errWorkspaceLocked
		}
		return nil, err
	}
	return file, nil
}
