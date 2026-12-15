//go:build linux || darwin

// Package project uses only the selected report and deterministic delivery paths.
package project

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"golang.org/x/sys/unix"
)

type Host struct {
	root     *os.File
	identity string
}

func (h *Host) Identity() string { return h.identity }

func Open(path string) (*Host, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("BEAN_PROJECT_ROOT must be an absolute directory")
	}
	fd, e := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, e
	}
	var st unix.Stat_t
	if e = unix.Fstat(fd, &st); e != nil {
		_ = unix.Close(fd)
		return nil, e
	}
	return &Host{os.NewFile(uintptr(fd), "project"), fmt.Sprintf("%d:%d", st.Dev, st.Ino)}, nil
}
func (h *Host) Close() error { return h.root.Close() }
func (h *Host) parent(path string, create bool) (*os.File, string, error) {
	if !filepath.IsLocal(path) || filepath.Clean(path) != path {
		return nil, "", domain.Denied
	}
	parts := strings.Split(path, "/")
	dir := h.root
	for _, part := range parts[:len(parts)-1] {
		if create {
			e := unix.Mkdirat(int(dir.Fd()), part, 0700)
			if e == nil || errors.Is(e, unix.EEXIST) {
				// The caller will sync the final parent. Sync each ancestor
				// too, including any directories left by an interrupted publish.
				e = dir.Sync()
			}
			if e != nil {
				if dir != h.root {
					dir.Close()
				}
				return nil, "", e
			}
		}
		fd, e := unix.Openat(int(dir.Fd()), part, unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if dir != h.root {
			dir.Close()
		}
		if e != nil {
			return nil, "", e
		}
		dir = os.NewFile(uintptr(fd), "directory")
	}
	if dir == h.root {
		return nil, "", domain.Denied
	}
	return dir, parts[len(parts)-1], nil
}
func openReport(dir *os.File, name string) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	fd, e := unix.Openat(int(dir.Fd()), name, unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if e != nil {
		return nil, st, e
	}
	f := os.NewFile(uintptr(fd), "report")
	if e = unix.Fstat(fd, &st); e != nil {
		_ = f.Close()
		return nil, st, e
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		_ = f.Close()
		return nil, st, domain.Denied
	}
	return f, st, nil
}

func readReport(f *os.File, limit int) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if e != nil {
		return nil, e
	}
	if len(b) > limit {
		return nil, domain.Invalid
	}
	return b, nil
}

func read(dir *os.File, name string) ([]byte, error) {
	return readBounded(dir, name, domain.MaxReport)
}

func readBounded(dir *os.File, name string, limit int) ([]byte, error) {
	f, _, err := openReport(dir, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readReport(f, limit)
}
func (h *Host) Read(path string) ([]byte, error) {
	dir, name, e := h.parent(path, false)
	if e != nil {
		return nil, e
	}
	defer dir.Close()
	return read(dir, name)
}

// Lock cooperating outbox processes. A process exit releases the lock. Restore
// an interrupted capture before any process reads or changes this entry.
func prepareCopy(dir *os.File, name string, limit int) error {
	fd := int(dir.Fd())
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		return err
	}
	stage := ".ack-" + name
	if _, err := readBounded(dir, stage, limit); errors.Is(err, unix.ENOENT) {
		return nil
	} else if err != nil {
		return err
	}
	if err := renameExclusive(fd, stage, name); err != nil {
		return fmt.Errorf("retained conflicting local copy %s: %w", stage, domain.Changed)
	}
	return dir.Sync()
}

func (h *Host) ReadCopy(path string) ([]byte, error) {
	dir, name, err := h.parent(path, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err = prepareCopy(dir, name, domain.MaxReport); err != nil {
		return nil, err
	}
	data, err := read(dir, name)
	if name == "candidate.go" && errors.Is(err, unix.ENOENT) {
		stage := ".saving-" + name
		if file, _, stageErr := openReport(dir, stage); stageErr == nil {
			_ = file.Close()
			return nil, fmt.Errorf("candidate.go is missing (%w) and %s may be incomplete. "+
				"Keep it and compare it with the original before retrying", err, stage)
		}
	}
	return data, err
}

func (h *Host) ReadWorkflowCopy(path, digest string) ([]byte, error) {
	dir, name, err := h.parent(path, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	const limit = domain.MaxWorkflowCompletionJSON
	if err := prepareCopy(dir, name, limit); err != nil {
		return nil, err
	}
	data, err := readBounded(dir, name, limit)
	if !errors.Is(err, unix.ENOENT) {
		return data, err
	}
	// Save may have written the full body and exited before publishing its
	// name. Recover only the exact bytes identified by the durable digest.
	stage := ".saving-" + name
	file, _, err := openReport(dir, stage)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err = readReport(file, limit)
	if err != nil {
		return nil, err
	}
	if domain.Hash(data) != digest {
		return nil, domain.Pending
	}
	if err := file.Sync(); err != nil {
		return nil, err
	}
	if err := renameExclusive(int(dir.Fd()), stage, name); err != nil {
		return nil, err
	}
	if err := confirmPublication(dir, name, data, limit); err != nil {
		return nil, err
	}
	return data, nil
}

// RemoveCopy is for the worker's private outbox. Capture the directory entry
// first, then check the captured bytes. Never replace a concurrent new entry.
func (h *Host) RemoveCopy(path string, expected []byte) error {
	return h.removeCopy(path, expected, domain.MaxReport)
}

func (h *Host) RemoveWorkflowCopy(path string, expected []byte) error {
	return h.removeCopy(path, expected, domain.MaxWorkflowCompletionJSON)
}

func (h *Host) removeCopy(path string, expected []byte, limit int) error {
	dir, name, err := h.parent(path, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err = prepareCopy(dir, name, limit); err != nil {
		return err
	}
	fd := int(dir.Fd())
	saving := ".saving-" + name
	stage, stageErr := readBounded(dir, saving, limit)
	hasStage := stageErr == nil
	if hasStage && !bytes.Equal(stage, expected) {
		return domain.Changed
	}
	if !hasStage && !errors.Is(stageErr, unix.ENOENT) {
		return stageErr
	}
	initial, err := readBounded(dir, name, limit)
	if errors.Is(err, unix.ENOENT) && hasStage {
		if err = renameExclusive(fd, saving, name); err != nil {
			return err
		}
		initial, err, hasStage = stage, nil, false
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(initial, expected) {
		return domain.Changed
	}
	tmp := ".ack-" + name
	if err = renameExclusive(fd, name, tmp); err != nil {
		return err
	}
	got, err := readBounded(dir, tmp, limit)
	matched := err == nil && bytes.Equal(got, expected)
	if matched && hasStage {
		stage, err = readBounded(dir, saving, limit)
		matched = err == nil && bytes.Equal(stage, expected)
		if matched {
			if err = unix.Unlinkat(fd, saving, 0); err != nil {
				return err
			}
		}
	}
	if !matched {
		// A changed entry stays available. If the original name is taken,
		// keep the captured entry too and identify it to the operator.
		if err = renameExclusive(fd, tmp, name); err != nil {
			return fmt.Errorf("copy changed; retained %s in %s: %w", tmp, filepath.Dir(path), domain.Changed)
		}
		if err = dir.Sync(); err != nil {
			return err
		}
		return domain.Changed
	}
	if err = unix.Unlinkat(fd, tmp, 0); err != nil {
		return err
	}
	return dir.Sync()
}

// Publish never replaces an existing directory entry. Rename a complete file and
// verify the bytes under the requested name, including after a lost receipt.
func (h *Host) Publish(path string, b []byte) error {
	return h.publish(path, b, domain.MaxReport, false)
}

// PublishCheckpoint uses the checkpoint size budget and the same exclusive publication.
func (h *Host) PublishCheckpoint(path string, b []byte) error {
	if len(b) > domain.MaxCheckpoint {
		return domain.Invalid
	}
	return h.publish(path, b, domain.MaxCheckpoint, false)
}

func (h *Host) SaveCopy(path string, b []byte) error {
	return h.publish(path, b, domain.MaxReport, true)
}

func (h *Host) SaveWorkflowCopy(path string, b []byte) error {
	if len(b) > domain.MaxWorkflowCompletionJSON {
		return domain.Invalid
	}
	return h.publish(path, b, domain.MaxWorkflowCompletionJSON, true)
}

func (h *Host) publish(path string, b []byte, limit int, private bool) error {
	dir, name, e := h.parent(path, true)
	if e != nil {
		return e
	}
	defer dir.Close()
	fd := int(dir.Fd())
	tmp := ".bean-" + rand.Text()
	if private {
		if e = prepareCopy(dir, name, limit); e != nil {
			return e
		}
		tmp = ".saving-" + name
		current, err := readBounded(dir, name, limit)
		exists := err == nil
		if exists && !bytes.Equal(current, b) {
			return domain.Changed
		}
		if !exists && !errors.Is(err, unix.ENOENT) {
			return err
		}
		// A failed save has not been sent. Resume only the original bytes.
		stage, err := readBounded(dir, tmp, limit)
		if err == nil {
			if !bytes.HasPrefix(b, stage) {
				return domain.Changed
			}
			if !exists && bytes.Equal(stage, b) {
				// The stage may have been written before the previous process
				// synced it. Sync it before publishing the only complete copy.
				n, err := unix.Openat(fd, tmp, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
				if err != nil {
					return err
				}
				err = unix.Fsync(n)
				unix.Close(n)
				if err != nil {
					return err
				}
				if err = renameExclusive(fd, tmp, name); err != nil {
					return err
				}
				return dir.Sync()
			}
			if e = unix.Unlinkat(fd, tmp, 0); e != nil {
				return e
			}
		} else if !errors.Is(err, unix.ENOENT) {
			return err
		}
		// A repeat save must not create another temporary copy of a file that
		// was already made durable and might now be awaiting acknowledgement.
		if exists {
			return dir.Sync()
		}
	}
	n, e := unix.Openat(fd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if e != nil {
		return e
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = unix.Unlinkat(fd, tmp, 0)
		}
	}()
	f := os.NewFile(uintptr(n), "candidate")
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	e = renameExclusive(fd, tmp, name)
	if e == nil {
		cleanup = false
	} else if private && errors.Is(e, unix.EEXIST) {
		got, err := readBounded(dir, name, limit)
		if err != nil || !bytes.Equal(got, b) {
			// A new external entry won the name. Preserve both versions.
			cleanup = false
			return domain.Changed
		}
	}
	if e != nil && !errors.Is(e, unix.EEXIST) {
		return e
	}
	if cleanup {
		if e = unix.Unlinkat(fd, tmp, 0); e != nil {
			return e
		}
		cleanup = false
	}
	return confirmPublication(dir, name, b, limit)
}

// Confirm durability of the inode at the published name, including when
// recovery found a byte-identical file already there.
func confirmPublication(dir *os.File, name string, content []byte, limit int) error {
	f, before, err := openReport(dir, name)
	if err != nil {
		return domain.Pending
	}
	defer f.Close()
	got, err := readReport(f, limit)
	if err != nil || !bytes.Equal(got, content) {
		return domain.Pending
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = dir.Sync(); err != nil {
		return err
	}
	current, after, err := openReport(dir, name)
	if err != nil {
		return domain.Pending
	}
	defer current.Close()
	if before.Dev != after.Dev || before.Ino != after.Ino {
		return domain.Pending
	}
	got, err = readReport(current, limit)
	if err != nil || !bytes.Equal(got, content) {
		return domain.Pending
	}
	return nil
}
