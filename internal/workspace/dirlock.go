package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrLocked reports that another write session currently holds the local
// directory lock.
var ErrLocked = errors.New("workspace operation is already running")

// DirLock is one held local per-directory write lock.
type DirLock struct {
	path    string
	release func()
	once    sync.Once
}

// Release frees the directory lock. It is safe to call more than once.
func (l *DirLock) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.release != nil {
			l.release()
		}
	})
}

// Path returns the underlying lock file path.
func (l *DirLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// NormalizeDir returns the canonical, symlink-resolved directory path used as
// the local write-lock key.
func NormalizeDir(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("directory root must not be empty")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs), nil
}

// DirLockPath returns ~/.bean/locks/dir-<name>-<hash12>.lock for a directory.
func DirLockPath(root string) (string, error) {
	norm, err := NormalizeDir(root)
	if err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New("cannot determine user home directory for directory lock")
	}
	sum := sha256.Sum256([]byte(filepath.ToSlash(norm)))
	name := sanitizeLockName(filepath.Base(norm))
	if name == "" {
		name = "dir"
	}
	return filepath.Join(home, ".bean", "locks", "dir-"+name+"-"+hex.EncodeToString(sum[:])[:12]+".lock"), nil
}

func sanitizeLockName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}

// TryLockDir attempts to acquire the local directory lock without waiting.
// It returns (nil, false, nil) when another holder owns the lock.
func TryLockDir(root string) (*DirLock, bool, error) {
	path, err := DirLockPath(root)
	if err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, false, err
	}
	release, err := lock(path, true)
	if errors.Is(err, ErrLocked) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &DirLock{path: path, release: release}, true, nil
}

// AcquireDir waits until the directory lock is available or ctx is cancelled.
// It polls the non-blocking lock so a waiting session can always be cancelled.
func AcquireDir(ctx context.Context, root string) (*DirLock, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		held, ok, err := TryLockDir(root)
		if err != nil {
			return nil, err
		}
		if ok {
			return held, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// DirLockHeld reports whether a directory lock is currently held by another
// writer in this or another process.
func DirLockHeld(root string) (bool, error) {
	held, ok, err := TryLockDir(root)
	if err != nil {
		return false, err
	}
	if ok {
		held.Release()
		return false, nil
	}
	return true, nil
}

// FormatDirConflictPrompt returns the single-line Chinese prompt shown when a
// second write session targets an already-active directory.
func FormatDirConflictPrompt() string {
	return "当前目录已有活跃会话：[W] 新建 Worktree / [Enter] 同目录排队 / [Esc] 取消"
}
