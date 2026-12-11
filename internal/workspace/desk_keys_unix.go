//go:build linux || darwin

package workspace

import "golang.org/x/sys/unix"

func waitForDeskEscapeByte(fd int) (bool, error) {
	// An Escape prefix can arrive in a separate read from the rest of a key.
	const escapeSequenceWaitMS = 150
	if fd < 0 {
		return false, unix.EBADF
	}
	for {
		var ready int
		var err error
		if fd < unix.FD_SETSIZE {
			var input unix.FdSet
			input.Set(fd)
			timeout := unix.Timeval{Usec: escapeSequenceWaitMS * 1000}
			ready, err = unix.Select(fd+1, &input, nil, nil, &timeout)
		} else {
			poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
			ready, err = unix.Poll(poll, escapeSequenceWaitMS)
		}
		if err != unix.EINTR {
			return ready > 0, err
		}
	}
}
