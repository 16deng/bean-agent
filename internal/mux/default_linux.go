//go:build linux

package mux

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// runDefaultAttached makes `bean mux` persistent by default: attach to the
// project's running daemon, or start a detached background daemon and attach.
func runDefaultAttached(name, dir string, opts DaemonOptions, in, out *os.File) error {
	if err := ValidDaemonName(name); err != nil {
		return err
	}
	sockPath, err := daemonSocketPath(name)
	if err != nil {
		return err
	}
	info, queryErr := queryDaemonInfo(sockPath)
	if queryErr == nil {
		if !sameDirectory(info.Dir, dir) {
			return fmt.Errorf("mux session %q belongs to another directory %s; use another --name", name, info.Dir)
		}
	} else if err := startDetachedDaemon(name, dir, opts, sockPath); err != nil {
		return err
	}
	return AttachDaemon(name, in, out)
}

// daemonLaunchArgs builds the arguments (leading "mux") used to re-exec the
// current bean binary as a detached daemon.
func daemonLaunchArgs(opts DaemonOptions) []string {
	args := []string{"mux", "daemon", "--name", opts.Name, "--dir", opts.Dir}
	if strings.TrimSpace(opts.HarnessesPath) != "" {
		args = append(args, "--harnesses", opts.HarnessesPath)
	}
	if strings.TrimSpace(opts.MainCmd) != "" {
		args = append(args, "--main", opts.MainCmd)
	}
	for _, w := range opts.Workers {
		args = append(args, "--worker", w.name+":"+w.spec)
	}
	return args
}

func sameDirectory(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return false
	}
	absA, absB = filepath.Clean(absA), filepath.Clean(absB)
	if absA == absB {
		return true
	}
	realA, errA := filepath.EvalSymlinks(absA)
	realB, errB := filepath.EvalSymlinks(absB)
	return errA == nil && errB == nil && filepath.Clean(realA) == filepath.Clean(realB)
}

func startDetachedDaemon(name, dir string, opts DaemonOptions, sockPath string) error {
	opts.Name = name
	opts.Dir = dir
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve bean executable: %w", err)
	}
	logPath := filepath.Join(filepath.Dir(sockPath), name+".log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return fmt.Errorf("open mux daemon log %s: %w", logPath, err)
	}
	_ = logFile.Chmod(0600)
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		_ = logFile.Close()
		return err
	}
	cmd := exec.Command(exe, daemonLaunchArgs(opts)...)
	cmd.Stdin = devNull
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	startErr := cmd.Start()
	_ = devNull.Close()
	_ = logFile.Close()
	if startErr != nil {
		return fmt.Errorf("start bean mux daemon: %w", startErr)
	}

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if info, qerr := queryDaemonInfo(sockPath); qerr == nil {
			if !sameDirectory(info.Dir, dir) {
				_ = cmd.Process.Kill()
				<-exited
				return fmt.Errorf("mux session %q belongs to another directory %s; use another --name", name, info.Dir)
			}
			return nil
		}
		select {
		case waitErr := <-exited:
			// A concurrent `bean mux` may have won the socket while ours exited
			// with "already running"; attach to that equivalent daemon if so.
			if info, qerr := queryDaemonInfo(sockPath); qerr == nil && sameDirectory(info.Dir, dir) {
				return nil
			}
			if waitErr == nil {
				waitErr = errors.New("daemon exited before listening")
			}
			return fmt.Errorf("start bean mux daemon: %v (log: %s)", waitErr, logPath)
		default:
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			<-exited
			return fmt.Errorf("timed out waiting for bean mux daemon (log: %s)", logPath)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
