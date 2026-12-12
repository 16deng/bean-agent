//go:build linux || darwin

package workerengine

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"golang.org/x/sys/unix"
)

const maxSessionBytes = 1024

// StateDir leaves parent traversal to the filesystem: a symlink followed by
// ".." need not lead back to its lexical parent. Strip trailing slashes and
// dot components so O_NOFOLLOW still applies to the state directory itself.
func StateDir(path string) string {
	if !slices.Contains(strings.Split(path, "/"), "..") {
		return filepath.Clean(path) // Preserve the usual pairing receipt.
	}
	for len(path) > 1 && (strings.HasSuffix(path, "/") || strings.HasSuffix(path, "/.")) {
		path = path[:len(path)-1]
	}
	return path
}

// LoadSession reads the identity from a paired state directory. As at pairing,
// the caller chooses a trusted parent directory.
func LoadSession(state string) (domain.DeviceSession, error) {
	if state == "" {
		return domain.DeviceSession{}, errWorkerSession
	}
	dir, err := unix.Open(StateDir(state), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return domain.DeviceSession{}, errWorkerSession
	}
	defer unix.Close(dir)

	uid := uint32(os.Geteuid())
	var st unix.Stat_t
	if unix.Fstat(dir, &st) != nil || st.Uid != uid || st.Mode&0077 != 0 {
		return domain.DeviceSession{}, errWorkerSession
	}
	fd, err := unix.Openat(dir, SessionFile, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return domain.DeviceSession{}, errWorkerSession
	}
	f := os.NewFile(uintptr(fd), SessionFile)
	defer f.Close()
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG ||
		st.Uid != uid || st.Mode&0077 != 0 || st.Nlink != 1 {
		return domain.DeviceSession{}, errWorkerSession
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxSessionBytes+1))
	if err != nil || len(raw) > maxSessionBytes {
		return domain.DeviceSession{}, errWorkerSession
	}
	s, err := client.DecodeDeviceSession(raw)
	if err != nil {
		return domain.DeviceSession{}, errWorkerSession
	}
	return s, nil
}
