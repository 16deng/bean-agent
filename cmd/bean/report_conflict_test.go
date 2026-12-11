//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func TestReportConflictCLI(t *testing.T) {
	f := titleProject(t)
	f.call(f.main, "", "delegate", "1", plan(t, f, true))
	edits := [][]byte{[]byte("# 手改一\n"), {}, {0, 255, 1}}
	for i, body := range edits {
		put(t, f.root, domain.Report, string(body))
		if i == 0 {
			f.call(f.worker, "preimage_changed", "fixture-worker", "1")
		}
		f.call(f.worker, "preimage_changed", "publish", "1")
		f.call(f.worker, "preimage_changed", "publish", "1")
		fileIs(t, f.root, domain.Report, string(body))
	}
	projectPath := filepath.Join(f.root, domain.Report)
	if err := os.Remove(projectPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.root, "private/note.md"), projectPath); err != nil {
		t.Fatal(err)
	}
	f.call(f.worker, "artifact_pending", "publish", "1")
	if err := os.Remove(projectPath); err != nil {
		t.Fatal(err)
	}
	put(t, f.root, domain.Report, "# another edit\n")
	f.stop()
	f.start()
	delivery := f.call(f.main, "", "delivery", "1")
	attempt := delivery["attempt_id"].(string)
	if delivery["actual_path"] != nil || delivery["issue_state"] != "awaiting_acceptance" {
		t.Fatal(delivery)
	}
	ordinary, err := json.Marshal(delivery)
	if err != nil || bytes.Contains(ordinary, []byte(base64.StdEncoding.EncodeToString(edits[0]))) {
		t.Fatal("manual bytes in ordinary delivery", err)
	}
	for _, token := range []string{f.main, f.worker} {
		f.call(token, "scope_denied", "conflicts", "1")
		f.call(token, "scope_denied", "conflict", "1", attempt, domain.Hash(edits[0]))
	}
	history := f.call(f.owner, "", "conflicts", "1")
	records := history["conflicts"].([]any)
	if len(records) != len(edits) {
		t.Fatal(history)
	}
	for _, body := range edits {
		hash := domain.Hash(body)
		var listed bool
		for _, raw := range records {
			row := raw.(map[string]any)
			if row["current_sha256"] == hash && row["issue_id"] == delivery["issue_id"] && row["attempt_id"] == attempt && row["run_id"] == 1.0 && row["thread_id"] == domain.Thread && row["path"] == domain.Report && row["current"] == nil {
				listed = true
			}
		}
		if !listed {
			t.Fatalf("missing summary for %s", hash)
		}
		view := f.call(f.owner, "", "conflict", "1", attempt, hash)
		for label, want := range map[string][]byte{"base": []byte(before), "current": body, "candidate": []byte(after)} {
			b64, ok := view[label].(string)
			if !ok {
				t.Fatalf("missing %s bytes", label)
			}
			got, err := base64.StdEncoding.DecodeString(b64)
			if err != nil || !bytes.Equal(got, want) || view[label+"_sha256"] != domain.Hash(want) {
				t.Fatalf("wrong %s of %s: %v", label, hash, err)
			}
		}
	}
	f.call(f.owner, "not_found", "conflict", "2", attempt, domain.Hash(edits[0]))
	f.call(f.owner, "not_found", "conflict", "1", attempt, strings.Repeat("0", 64))
	f.call(f.owner, "invalid_request", "conflict", "1", attempt, "invalid")
	f.call(f.main, "artifact_pending", "accept", "1", expectedHash)
	fileIs(t, f.root, domain.Report, "# another edit\n")
	fileIs(t, f.root, domain.CandidateFile(1), after)
}

func TestReportConflictLegacyAttempt(t *testing.T) {
	f := titleProject(t)
	f.call(f.main, "", "delegate", "1", plan(t, f, true))
	f.call(f.worker, "", "fixture-worker", "1")
	db, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	// A succeeded run upgraded from before 005.sql never received a claim ID.
	if _, err = db.Exec(t.Context(), "UPDATE bean_runs SET attempt_id=NULL WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	body := "manual legacy bytes"
	put(t, f.root, domain.Report, body)
	f.call(f.worker, "preimage_changed", "publish", "1")
	f.stop()
	f.start()
	r := f.call(f.owner, "", "conflict", "1", "-", domain.Hash([]byte(body)))
	if r["attempt_id"] != "" || r["current"] != base64.StdEncoding.EncodeToString([]byte(body)) {
		t.Fatal(r)
	}
}
