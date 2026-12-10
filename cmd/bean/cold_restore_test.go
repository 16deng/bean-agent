//go:build linux || darwin

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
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
		Report              string `json:"report_sha256"`
		Stopped             bool   `json:"source_stopped"`
		Distinct            bool   `json:"distinct_clusters"`
		SameRoot            bool   `json:"same_bound_root"`
		Private             bool   `json:"unselected_preserved"`
		CorruptRejected     bool   `json:"corrupt_rejected"`
		ManualPreserved     bool   `json:"manual_preserved"`
		DBArchiveRejected   bool   `json:"db_archive_rejected"`
		CleanAfterDBArchive bool   `json:"db_clean_after_db_archive_refusal"`
		CleanAfterCopy      bool   `json:"db_clean_after_copy_refusal"`
		CleanAfterManual    bool   `json:"db_clean_after_manual_refusal"`
		FreshBeforeSuccess  bool   `json:"db_fresh_before_success"`
		ModesRestored       bool   `json:"selected_modes_restored"`
		UIDMatchesCurrent   bool   `json:"selected_uid_matches_current"`
		Issue               int    `json:"issue"`
		Run                 int    `json:"run"`
		Signed              string `json:"accepted_sha256"`
	}
	if err := json.Unmarshal(out, &r); err != nil || !r.Stopped || !r.Distinct || !r.SameRoot || !r.Private || !r.CorruptRejected || !r.ManualPreserved || !r.DBArchiveRejected || !r.CleanAfterDBArchive || !r.CleanAfterCopy || !r.CleanAfterManual || !r.FreshBeforeSuccess || !r.ModesRestored || !r.UIDMatchesCurrent || r.Issue != 1 || r.Run != 1 || len(r.Signed) != 64 {
		t.Fatalf("bad recovery receipt: %v %s", err, out)
	}
	expectedReport := fmt.Sprintf("%x", sha256.Sum256([]byte("# Local\n\nkeep\n")))
	if r.Report != expectedReport {
		t.Fatalf("restored selected report = %s, want %s", r.Report, expectedReport)
	}
	t.Logf("%s", out)
}
