//go:build linux

package codex

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

const nativeHomeMarker = "bean-agent Codex thread state v1\n"

// Hold the directory lease for the lifetime of the App Server. Config points
// to that process's scratch work directory, so another launch must wait.
func lockNativeHome(dir string, create bool) (release func(), err error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, errors.New("persistent Codex state needs an absolute private directory")
	}
	if !protectedNativeParent(filepath.Dir(dir)) {
		return nil, errors.New("persistent Codex state needs protected parent directories")
	}
	if create {
		if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	var info unix.Stat_t
	if err = unix.Fstat(fd, &info); err != nil || info.Mode&0077 != 0 || int(info.Uid) != os.Geteuid() {
		_ = unix.Close(fd)
		return nil, errors.New("persistent Codex state must be owned and private")
	}
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = unix.Close(fd)
		return nil, errors.New("persistent Codex state is in use")
	}
	unlock := sync.OnceFunc(func() {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = unix.Close(fd)
	})
	defer func() {
		if err != nil {
			unlock()
		}
	}()
	if err = verifyNativeHome(dir, create); err != nil {
		return nil, err
	}
	return unlock, nil
}

func protectedNativeParent(path string) bool {
	// Check the root first so each subsequent name is anchored by a protected
	// directory. The namespace root has no replaceable parent entry. Sticky
	// directories such as /tmp protect entries owned by the caller or root.
	parent := filepath.Dir(path)
	if parent != path && !protectedNativeParent(parent) {
		return false
	}
	var info unix.Stat_t
	return unix.Lstat(path, &info) == nil && info.Mode&unix.S_IFMT == unix.S_IFDIR &&
		(path == "/" || info.Uid == 0 || int(info.Uid) == os.Geteuid()) &&
		(info.Mode&0022 == 0 || info.Mode&unix.S_ISVTX != 0)
}

func verifyNativeHome(dir string, create bool) error {
	marker := filepath.Join(dir, ".bean-native-thread")
	info, err := os.Lstat(marker)
	if errors.Is(err, os.ErrNotExist) && create {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			return errors.New("persistent Codex state is not a BeanAgent thread directory")
		}
		return writeNativeFile(dir, marker, []byte(nativeHomeMarker))
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() != int64(len(nativeHomeMarker)) {
		return errors.New("persistent Codex state has an invalid thread marker")
	}
	content, err := os.ReadFile(marker)
	if err != nil || string(content) != nativeHomeMarker {
		return errors.New("persistent Codex state has an invalid thread marker")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == "auth.json" || entry.Type()&os.ModeSymlink != 0 {
			return errors.New("persistent Codex state cannot contain a login file or external link")
		}
	}
	return nil
}
