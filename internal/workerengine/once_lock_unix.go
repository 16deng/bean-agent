//go:build linux || darwin

package workerengine

import (
	"errors"

	"golang.org/x/sys/unix"
)

// Claim and Start may both replay. Serialize discovery through acknowledgement
// on this paired state, independently of the outbox's per-attempt locks.
func lockWorkerState(dir string) (func(), error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errWorkerSession
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(fd)
		return nil, errors.New("cannot lock worker state for single execution")
	}
	return func() { _ = unix.Close(fd) }, nil
}
