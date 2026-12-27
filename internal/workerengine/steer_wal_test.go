package workerengine

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func steerWALFixture(id int64, text string) domain.RunSteer {
	return domain.RunSteer{
		ID: id, ProjectID: "project_steer", RunID: "run_" + strings.Repeat("a", 64),
		Attempt: 1, IssueID: "issue_1", Actor: "owner", Text: text,
	}
}

func TestSteerWALRecordsIntentBeforeWriteAndNeverRewrites(t *testing.T) {
	state := t.TempDir()
	wal, err := openSteerWAL(state)
	if err != nil {
		t.Fatal(err)
	}
	steer := steerWALFixture(7, "secret steering text")
	now := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)

	rec, shouldWrite, err := wal.prepare(steer, now)
	if err != nil || !shouldWrite || rec.Status != steerWALWriting || rec.SteerID != steer.ID ||
		rec.RunID != steer.RunID || rec.Attempt != steer.Attempt || rec.TextSHA256 != domain.Hash([]byte(steer.Text)) {
		t.Fatalf("fresh prepare = %+v shouldWrite=%v err=%v", rec, shouldWrite, err)
	}
	path, err := wal.recordPath(steer.RunID, steer.Attempt, steer.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("writing record not durable before PTY write: %v", err)
	}
	if strings.Contains(string(raw), steer.Text) {
		t.Fatal("WAL stored steer plaintext instead of only its digest")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("WAL file permissions = %v err=%v", info.Mode().Perm(), err)
		}
		dirInfo, err := os.Stat(filepath.Dir(path))
		if err != nil || dirInfo.Mode().Perm() != 0700 {
			t.Fatalf("WAL dir permissions = %v err=%v", dirInfo.Mode().Perm(), err)
		}
	}

	// Simulated crash after intent: a restarted process must report unknown
	// instead of deciding to inject the bytes again.
	restarted, err := openSteerWAL(state)
	if err != nil {
		t.Fatal(err)
	}
	rec, shouldWrite, err = restarted.prepare(steer, now.Add(time.Second))
	if err != nil || shouldWrite || rec.Status != domain.SteerStatusDeliveryUnknown {
		t.Fatalf("crash recovery prepare = %+v shouldWrite=%v err=%v", rec, shouldWrite, err)
	}
	if _, err := restarted.complete(steer, domain.SteerStatusWrittenToPTY, now.Add(2*time.Second)); !errors.Is(err, domain.WrongState) {
		t.Fatalf("unknown->written err = %v", err)
	}
	rec, shouldWrite, err = restarted.prepare(steer, now.Add(3*time.Second))
	if err != nil || shouldWrite || rec.Status != domain.SteerStatusDeliveryUnknown {
		t.Fatalf("second recovery prepare = %+v shouldWrite=%v err=%v", rec, shouldWrite, err)
	}
}

func TestSteerWALCompletedWriteIsReportedNotReinjected(t *testing.T) {
	state := t.TempDir()
	wal, err := openSteerWAL(state)
	if err != nil {
		t.Fatal(err)
	}
	steer := steerWALFixture(8, "normal steer")
	now := time.Date(2026, 12, 24, 14, 10, 0, 0, time.UTC)
	if _, shouldWrite, err := wal.prepare(steer, now); err != nil || !shouldWrite {
		t.Fatalf("prepare = %v/%v", shouldWrite, err)
	}
	rec, err := wal.complete(steer, domain.SteerStatusWrittenToPTY, now.Add(time.Second))
	if err != nil || rec.Status != domain.SteerStatusWrittenToPTY {
		t.Fatalf("complete written = %+v err=%v", rec, err)
	}
	if _, err := wal.complete(steer, domain.SteerStatusDeliveryUnknown, now.Add(2*time.Second)); !errors.Is(err, domain.WrongState) {
		t.Fatalf("written->unknown err = %v", err)
	}
	if _, err := wal.complete(steer, domain.SteerStatusQueued, now.Add(2*time.Second)); !errors.Is(err, domain.Invalid) {
		t.Fatalf("invalid status complete err = %v", err)
	}
	restarted, err := openSteerWAL(state)
	if err != nil {
		t.Fatal(err)
	}
	rec, shouldWrite, err := restarted.prepare(steer, now.Add(3*time.Second))
	if err != nil || shouldWrite || rec.Status != domain.SteerStatusWrittenToPTY {
		t.Fatalf("restart prepare written = %+v shouldWrite=%v err=%v", rec, shouldWrite, err)
	}
}

func TestSteerWALRejectsTamperingAndBadScope(t *testing.T) {
	state := t.TempDir()
	wal, err := openSteerWAL(state)
	if err != nil {
		t.Fatal(err)
	}
	steer := steerWALFixture(9, "bound text")
	now := time.Date(2026, 12, 24, 14, 20, 0, 0, time.UTC)
	if _, _, err := wal.prepare(steer, now); err != nil {
		t.Fatal(err)
	}
	if _, err := wal.complete(steer, domain.SteerStatusDeliveryUnknown, now.Add(time.Second)); err != nil {
		t.Fatalf("complete unknown while writing: %v", err)
	}
	rec, shouldWrite, err := wal.prepare(steer, now.Add(2*time.Second))
	if err != nil || shouldWrite || rec.Status != domain.SteerStatusDeliveryUnknown {
		t.Fatalf("unknown prepare = %+v shouldWrite=%v err=%v", rec, shouldWrite, err)
	}
	changed := steer
	changed.Text = "different text"
	if _, _, err := wal.prepare(changed, now.Add(3*time.Second)); !errors.Is(err, domain.BadArtifact) {
		t.Fatalf("changed text err = %v", err)
	}

	corrupt := steer
	corrupt.ID = 10
	path, err := wal.recordPath(corrupt.RunID, corrupt.Attempt, corrupt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"steer_id":10,"run_id":"run_`+strings.Repeat("a", 64)+`","attempt":1,"status":"written_to_pty","text_sha256":"`+domain.Hash([]byte(corrupt.Text))+`","updated_at":"2026-12-24T14:20:00Z","extra":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := wal.prepare(corrupt, now); !errors.Is(err, domain.BadArtifact) {
		t.Fatalf("corrupt record err = %v", err)
	}

	badScope := steer
	badScope.RunID = "../escape"
	if _, _, err := wal.prepare(badScope, now); !errors.Is(err, domain.Invalid) {
		t.Fatalf("bad run scope err = %v", err)
	}
	if _, err := openSteerWAL(""); !errors.Is(err, domain.Invalid) {
		t.Fatalf("relative/empty state err = %v", err)
	}
	if _, err := openSteerWAL("relative-state"); !errors.Is(err, domain.Invalid) {
		t.Fatalf("relative state err = %v", err)
	}
}
