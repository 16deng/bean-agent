//go:build linux || darwin

package workspace

import "golang.org/x/sys/unix"

func waitForDeskEscapeByte(fd int) (bool, error) {
	// An Escape prefix can arrive in a separate read from the rest of a key.
	const escapeSequenceWaitMS = 150
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for {
		ready, err := unix.Poll(poll, escapeSequenceWaitMS)
		if err != unix.EINTR {
			return ready != 0, err
		}
	}
}
