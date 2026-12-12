package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ProbeWorkflowCommand checks the local offline command boundary without
// executing project code or trusting a launcher selected by the repository.
// Workers must still use the same sandboxCommand for the actual invocation.
func ProbeWorkflowCommand(ctx context.Context) error {
	unavailable := errors.New("local command isolation unavailable")
	netNS, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return unavailable
	}
	dir, err := os.MkdirTemp("", "bean-command-probe-")
	if err != nil {
		return unavailable
	}
	defer os.RemoveAll(dir)
	if os.WriteFile(filepath.Join(dir, ".git"), nil, 0600) != nil {
		return unavailable
	}

	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	const checks = `test "$PWD" = /work && test -c .git && test -z "${BEAN_PROBE+x}" &&
 test ! -e "$1" && ! ( : > .probe-write ) 2>/dev/null && readlink /proc/self/ns/net`
	cmd, err := sandboxCommand(probe, Config{Sandbox: "/usr/bin/bwrap"}, &workspaceTree{dir: dir}, []string{"/bin/sh", "-c", checks, "probe", dir})
	if err != nil {
		return unavailable
	}
	cmd.Env = []string{"BEAN_PROBE=outside"}
	out, err := cmd.Output()
	ns := strings.TrimSpace(string(out))
	if err != nil || !strings.HasPrefix(ns, "net:[") || ns == netNS {
		return unavailable
	}
	return nil
}
