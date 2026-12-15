package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func sandboxCommand(ctx context.Context, c Config, w *workspaceTree, argv []string) (*exec.Cmd, error) {
	if runtime.GOOS != "linux" {
		return nil, errors.New("project check isolation currently requires Linux and bubblewrap")
	}
	launcher := c.Sandbox
	if launcher == "" {
		launcher = "bwrap"
	}
	args := []string{"--unshare-all", "--die-with-parent", "--new-session", "--clearenv",
		"--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp", "--ro-bind", w.dir, "/work",
		"--ro-bind", "/dev/null", "/work/.git", "--chdir", "/work",
		"--setenv", "HOME", "/tmp", "--setenv", "LANG", "C.UTF-8",
		"--setenv", "GOCACHE", "/tmp/go-cache", "--setenv", "GOPATH", "/tmp/go",
		"--setenv", "GOPROXY", "off"}
	for _, system := range []string{"/usr", "/bin", "/lib", "/lib64", "/etc/ld.so.cache"} {
		if _, err := os.Stat(system); err == nil {
			args = append(args, "--ro-bind", system, system)
		}
	}
	paths := []string{"/usr/local/bin", "/usr/bin", "/bin"}
	for _, source := range c.Toolchain {
		if !filepath.IsAbs(source) {
			return nil, errors.New("read-only toolchain paths must be absolute")
		}
		root, err := filepath.EvalSymlinks(source)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(root)
		if err != nil || !info.IsDir() || root == "/" {
			return nil, errors.New("read-only toolchain entries must be explicit directories")
		}
		clean := filepath.Clean(source)
		for _, reserved := range []string{"/work", "/proc", "/dev", "/tmp"} {
			if clean == reserved || strings.HasPrefix(clean, reserved+"/") || strings.HasPrefix(reserved, clean+"/") {
				return nil, errors.New("toolchain mounts must be outside sandbox work and system paths")
			}
		}
		args = append(args, "--ro-bind", root, source)
		paths = append(paths, filepath.Join(source, "bin"))
	}
	args = append(args, "--setenv", "PATH", strings.Join(paths, ":"), "--")
	args = append(args, argv...)
	cmd := exec.CommandContext(ctx, launcher, args...)
	cmd.WaitDelay = 2 * time.Second
	return cmd, nil
}

func runChecks(ctx context.Context, c Config, w *workspaceTree, names []string) ([]TestResult, error) {
	if len(names) == 0 {
		names = sortedKeys(c.Checks)
	}
	if err := probeCheckSandbox(ctx, c, w); err != nil {
		return nil, err
	}
	results := make([]TestResult, 0, len(names))
	for _, name := range names {
		result, err := runCheck(ctx, c, w, c.Checks[name].Argv)
		if err != nil {
			return nil, err
		}
		result.Name = name
		results = append(results, result)
	}
	return results, nil
}

func probeCheckSandbox(ctx context.Context, c Config, w *workspaceTree) error {
	// Verify the launcher and isolation before running any project-supplied code.
	probe, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd, err := sandboxCommand(probe, c, w, []string{"/bin/sh", "-c", "test -d /work && test -c /work/.git"})
	if err == nil {
		err = cmd.Run()
	}
	if err != nil {
		return fmt.Errorf("project check sandbox unavailable: %w", err)
	}
	return nil
}

func runCheck(ctx context.Context, c Config, w *workspaceTree, argv []string) (TestResult, error) {
	checkCtx, finished := context.WithTimeout(ctx, 3*time.Minute)
	defer finished()
	cmd, err := sandboxCommand(checkCtx, c, w, argv)
	if err != nil {
		return TestResult{}, err
	}
	output := &limitedBuffer{Limit: 16 << 10}
	cmd.Stdout, cmd.Stderr = output, output
	err = cmd.Run()
	result := TestResult{Output: output.String()}
	var exit *exec.ExitError
	switch {
	case checkCtx.Err() != nil:
		return TestResult{}, checkCtx.Err()
	case errors.As(err, &exit):
		result.Exit = exit.ExitCode()
	case err != nil:
		return TestResult{}, err
	}
	if output.Truncated {
		result.Output += "\n[output truncated]\n"
	}
	return result, nil
}
