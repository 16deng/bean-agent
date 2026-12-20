//go:build linux

package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestRehearseAcceptedTitleCLI(t *testing.T) {
	if _, err := os.Stat("/usr/bin/git"); os.IsNotExist(err) {
		t.Skip("system Git unavailable")
	}
	f := titleProject(t)
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	refuse := func(token, fault string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), prog, args...)
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_TOKEN=" + token, "BEAN_ADDR=" + f.addr}
		var exit *exec.ExitError
		data, err := cmd.Output()
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(data) != 0 || strings.TrimSpace(string(exit.Stderr)) != fault {
			t.Fatalf("expected rehearsal refusal %s: %v", fault, err)
		}
	}
	repo, parent := t.TempDir(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "/usr/bin/git", append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Dir = repo
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Git: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--template=")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.invalid")
	put(t, repo, domain.Report, before)
	git("add", "--", domain.Report)
	git("commit", "-m", "base")
	base := git("rev-parse", "HEAD")
	h := plan(t, f, true)
	f.call(f.main, "", "delegate", "1", h)
	f.call(f.worker, "", "fixture-worker", "1")
	v := f.call(f.main, "", "delivery", "1")
	args := []string{"rehearse", "1", "1", v["attempt_id"].(string), "1", expectedHash, repo, base, parent}
	refuse(f.main, "invalid_state", args...)
	f.call(f.main, "", "accept", "1", expectedHash)
	// Neither the current project source nor the source repo's dirty bytes
	// are the frozen run input or the explicitly selected commit blob.
	put(t, f.root, domain.Report, "# Changed after acceptance\n")
	put(t, repo, domain.Report, "# Dirty local source\n")
	for _, token := range []string{f.owner, f.main} {
		r := f.call(token, "", args...)
		if r["schema"] != "bean.report-rehearsal.v1" || r["verdict"] != "exact" || r["cleanup"] != "removed" ||
			r["replayed_output_sha256"] != expectedHash || r["user_selected_base_commit"] != base {
			t.Fatal(r)
		}
	}
	refuse(f.worker, "scope_denied", args...)
	wrong := append([]string(nil), args...)
	wrong[2] = "2"
	refuse(f.owner, "artifact_mismatch", wrong...)
	put(t, f.root, domain.VersionFile(1), "# Tampered actual file\n")
	refuse(f.owner, "artifact_pending", args...)
	fileIs(t, repo, domain.Report, "# Dirty local source\n")
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Fatalf("private parent: %v, %v", entries, err)
	}
}
