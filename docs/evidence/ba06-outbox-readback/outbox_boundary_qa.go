package project

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// This file is compiled only by the QA overlay.
func qaOutboxDiskFault(stage, name string) error {
	mode := os.Getenv("BEAN_QA_OUTBOX_FAULT")
	isRead := mode == "durable-read-eio" && stage == "read" && strings.HasSuffix(name, "/sha256")
	isPartial := mode == "partial-save-eio" && stage == "write" && strings.HasSuffix(name, "/candidate.go")
	if !strings.HasPrefix(name, "pending/run-") || (!isRead && !isPartial) {
		return nil
	}
	root, marker := os.Getenv("BEAN_OUTBOX"), os.Getenv("BEAN_QA_OUTBOX_TRACE")
	if !filepath.IsAbs(root) || !filepath.IsAbs(marker) {
		return errors.New("QA outbox fault needs absolute fixture paths")
	}
	if _, err := os.Stat(marker); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Join(root, filepath.Dir(filepath.FromSlash(name)))
	digest, err := os.ReadFile(filepath.Join(dir, "sha256"))
	if err != nil || len(digest) != 64 {
		return fmt.Errorf("QA fault was reached without the written manifest: %w", err)
	}
	code, err := os.ReadFile(filepath.Join(dir, "candidate.go"))
	if isRead && (err != nil || len(code) == 0 || fmt.Sprintf("%x", sha256.Sum256(code)) != string(digest)) {
		return fmt.Errorf("QA read fault preceded the second complete write: %w", err)
	}
	if isPartial && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("QA second write fault did not leave only the manifest: %w", err)
	}
	f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, writeErr := fmt.Fprintf(f, "%s stage=%s path=%s bytes=%d sha256=%s\n", mode, stage, name, len(code), digest)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return &os.PathError{Op: stage, Path: name, Err: syscall.EIO}
}
