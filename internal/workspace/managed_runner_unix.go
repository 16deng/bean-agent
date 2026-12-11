//go:build linux || darwin

package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// Transfer the existing scheduler lock to the child. The lock stays held
// across exec, so two clients cannot start competing runners.
func (s Store) startManagedRunner() (<-chan error, error) {
	lock, err := lockFile(filepath.Join(s.Dir, "runner.lock"), true)
	if errors.Is(err, errWorkspaceLocked) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer lock.Close()

	binary, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(binary, "workspace", "--state", s.Dir, "run", "--managed")
	cmd.Dir = s.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{lock}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start background runner: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	return done, nil
}

func (s Store) runManaged(ctx context.Context) error {
	const lockFD = 3 // First ExtraFiles entry passed by startManagedRunner.
	unix.CloseOnExec(lockFD)
	lock := os.NewFile(lockFD, "runner.lock")
	defer lock.Close()
	info, err := lock.Stat()
	current, check := os.Lstat(filepath.Join(s.Dir, "runner.lock"))
	if err != nil || check != nil || !current.Mode().IsRegular() || !os.SameFile(info, current) {
		return errors.New("managed runner requires the workspace scheduler lock")
	}
	if err := unix.Flock(lockFD, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("managed runner lock: %w", err)
	}
	return s.runLocked(ctx, true)
}
