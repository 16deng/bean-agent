//go:build linux || darwin

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestColdRestoreFixture(t *testing.T) {
	if os.Getenv("BEAN_TEST_DATABASE_URL") == "" {
		t.Skip("run using scripts/test-postgres.sh")
	}
	bin := filepath.Join(t.TempDir(), "bean")
	goExe := os.Getenv("BEAN_GO")
	if goExe == "" {
		goExe = "go"
	}
	if out, e := exec.CommandContext(t.Context(), goExe, "build", "-o", bin, ".").CombinedOutput(); e != nil {
		t.Fatalf("build fixture: %v: %s", e, out)
	}
	cmd := exec.CommandContext(t.Context(), "python3", "../../scripts/verify-cold-restore.py", "--bean", bin)
	out, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatalf("cold restore: %v: %s", e, out)
	}
	var r struct {
		Stopped  bool   `json:"source_stopped"`
		Distinct bool   `json:"distinct_clusters"`
		SameRoot bool   `json:"same_bound_root"`
		Private  bool   `json:"unselected_preserved"`
		Issue    int    `json:"issue"`
		Run      int    `json:"run"`
		Signed   string `json:"accepted_sha256"`
	}
	if err := json.Unmarshal(out, &r); err != nil || !r.Stopped || !r.Distinct || !r.SameRoot || !r.Private || r.Issue != 1 || r.Run != 1 || len(r.Signed) != 64 {
		t.Fatalf("bad recovery receipt: %v %s", err, out)
	}
	t.Logf("%s", out)
}
