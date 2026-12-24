package workerengine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

// steerWALWriting is the durable intent recorded before any PTY bytes are
// written. A record still in this state after a crash means delivery is
// unknown and must never be re-injected.
const steerWALWriting = "writing"

const maxSteerWALRecordBytes = 4096

type steerWALRecord struct {
	Version    int       `json:"version"`
	SteerID    int64     `json:"steer_id"`
	RunID      string    `json:"run_id"`
	Attempt    int       `json:"attempt"`
	Status     string    `json:"status"`
	TextSHA256 string    `json:"text_sha256"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// steerWAL stores one durable intent/result record per mid-run steer in the
// private worker state directory. It never writes into the business repository.
type steerWAL struct {
	stateDir string
}

func openSteerWAL(stateDir string) (*steerWAL, error) {
	if stateDir == "" || !filepath.IsAbs(stateDir) {
		return nil, domain.Invalid
	}
	if err := ensureSteerWALDir(stateDir); err != nil {
		return nil, err
	}
	if err := ensureSteerWALDir(filepath.Join(stateDir, "steers")); err != nil {
		return nil, err
	}
	return &steerWAL{stateDir: stateDir}, nil
}

func ensureSteerWALDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("steer WAL path %s must be a real directory", dir)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}
	return nil
}

func (w *steerWAL) recordPath(runID string, attempt int, steerID int64) (string, error) {
	if w == nil || !domain.ValidRequestKey(runID) || attempt < 1 || attempt > math.MaxInt32 || steerID < 1 {
		return "", domain.Invalid
	}
	runDir := filepath.Join(w.stateDir, "steers", domain.Hash([]byte(runID)))
	attemptDir := filepath.Join(runDir, strconv.Itoa(attempt))
	if err := ensureSteerWALDir(runDir); err != nil {
		return "", err
	}
	if err := ensureSteerWALDir(attemptDir); err != nil {
		return "", err
	}
	return filepath.Join(attemptDir, strconv.FormatInt(steerID, 10)+".json"), nil
}

func validateSteerWALRecord(rec steerWALRecord) error {
	switch rec.Status {
	case steerWALWriting, domain.SteerStatusWrittenToPTY, domain.SteerStatusDeliveryUnknown:
	default:
		return domain.BadArtifact
	}
	if rec.Version != 1 || rec.SteerID < 1 || rec.Attempt < 1 || rec.Attempt > math.MaxInt32 ||
		!domain.ValidRequestKey(rec.RunID) || !domain.ValidDigest(rec.TextSHA256) || rec.UpdatedAt.IsZero() {
		return domain.BadArtifact
	}
	return nil
}

func (w *steerWAL) load(runID string, attempt int, steerID int64) (steerWALRecord, bool, error) {
	path, err := w.recordPath(runID, attempt, steerID)
	if err != nil {
		return steerWALRecord{}, false, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return steerWALRecord{}, false, nil
	}
	if err != nil {
		return steerWALRecord{}, false, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxSteerWALRecordBytes+1))
	if err != nil {
		return steerWALRecord{}, false, err
	}
	if len(raw) > maxSteerWALRecordBytes {
		return steerWALRecord{}, false, domain.BadArtifact
	}
	var rec steerWALRecord
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&rec) != nil || dec.Decode(new(any)) != io.EOF {
		return steerWALRecord{}, false, domain.BadArtifact
	}
	if err := validateSteerWALRecord(rec); err != nil || rec.RunID != runID || rec.Attempt != attempt || rec.SteerID != steerID {
		return steerWALRecord{}, false, domain.BadArtifact
	}
	rec.UpdatedAt = rec.UpdatedAt.UTC()
	return rec, true, nil
}

func syncSteerDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Sync(); err != nil && runtime.GOOS == "windows" {
		// Windows cannot fsync a directory handle; the file itself was synced.
		return nil
	} else if err != nil {
		return err
	}
	return nil
}

func (w *steerWAL) save(rec steerWALRecord) error {
	if err := validateSteerWALRecord(rec); err != nil {
		return err
	}
	path, err := w.recordPath(rec.RunID, rec.Attempt, rec.SteerID)
	if err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".steer-wal-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	committed = true
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	return syncSteerDir(dir)
}

// prepareSteerWAL decides whether fresh bytes may be written. An existing
// record always suppresses writing: a lingering "writing" intent is converted
// to delivery_unknown and only reported; written/unknown records are only
// reported again.
func (w *steerWAL) prepare(steer domain.RunSteer, now time.Time) (steerWALRecord, bool, error) {
	textHash := domain.Hash([]byte(steer.Text))
	rec, exists, err := w.load(steer.RunID, steer.Attempt, steer.ID)
	if err != nil {
		return steerWALRecord{}, false, err
	}
	if exists {
		if rec.TextSHA256 != textHash {
			return steerWALRecord{}, false, domain.BadArtifact
		}
		switch rec.Status {
		case steerWALWriting:
			rec.Status = domain.SteerStatusDeliveryUnknown
			rec.UpdatedAt = now.UTC()
			if err := w.save(rec); err != nil {
				return steerWALRecord{}, false, err
			}
			return rec, false, nil
		case domain.SteerStatusWrittenToPTY, domain.SteerStatusDeliveryUnknown:
			return rec, false, nil
		default:
			return steerWALRecord{}, false, domain.BadArtifact
		}
	}
	rec = steerWALRecord{
		Version: 1, SteerID: steer.ID, RunID: steer.RunID, Attempt: steer.Attempt,
		Status: steerWALWriting, TextSHA256: textHash, UpdatedAt: now.UTC(),
	}
	if err := w.save(rec); err != nil {
		return steerWALRecord{}, false, err
	}
	return rec, true, nil
}

// completeSteerWAL records the durable delivery outcome after a write attempt.
// Only writing may advance to a terminal state; a conflicting outcome is
// refused so a prior honest report can never be rewritten as success.
func (w *steerWAL) complete(steer domain.RunSteer, status string, now time.Time) (steerWALRecord, error) {
	if status != domain.SteerStatusWrittenToPTY && status != domain.SteerStatusDeliveryUnknown {
		return steerWALRecord{}, domain.Invalid
	}
	rec, exists, err := w.load(steer.RunID, steer.Attempt, steer.ID)
	if err != nil {
		return steerWALRecord{}, err
	}
	if !exists || rec.TextSHA256 != domain.Hash([]byte(steer.Text)) {
		return steerWALRecord{}, domain.BadArtifact
	}
	if rec.Status != steerWALWriting {
		if rec.Status == status {
			return rec, nil
		}
		return steerWALRecord{}, domain.WrongState
	}
	rec.Status = status
	rec.UpdatedAt = now.UTC()
	if err := w.save(rec); err != nil {
		return steerWALRecord{}, err
	}
	return rec, nil
}
