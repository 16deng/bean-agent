//go:build linux

package project

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
	"golang.org/x/sys/unix"
)

type IssueExportSelection struct {
	Run, Issue, Revision int
	Attempt, SHA256      string
}

func (s IssueExportSelection) Validate() error {
	if s.Run <= 0 || s.Issue <= 0 || s.Revision <= 0 || !domain.ValidRequestKey(s.Attempt) || !domain.ValidDigest(s.SHA256) {
		return domain.Invalid
	}
	return nil
}

type IssueExport struct {
	File   string `json:"file"`
	Digest string `json:"zip_sha256"`
	// DurabilityConfirmed reports successful fsync of the checked archive and
	// its immediate output directory. Crash persistence of the full receipt path
	// assumes that the output directory's entry in its parent and all ancestor
	// directory entries were already durable. This field does not guarantee
	// persistence of newly created or renamed directories along that path.
	// Path binding revalidation observes what the path resolves to at the time
	// of the check; it does not establish persistence.
	DurabilityConfirmed bool `json:"durability_confirmed"`
}

type issueExportManifest struct {
	Thread     string `json:"thread_id"`
	Run        int    `json:"run_id"`
	Issue      int    `json:"issue_id"`
	Attempt    string `json:"attempt_id"`
	Revision   int    `json:"revision"`
	AcceptedBy string `json:"accepted_by"`
	InputHash  string `json:"input_sha256"`
	OutputHash string `json:"output_sha256"`
	Bytes      int    `json:"bytes"`
}

// ExportIssueFiles publishes only the verified actual file from an authorized inspection.
// A nonempty receipt with an error means directory sync failed but the receipt
// path was revalidated against the same archive inode that was synced.
func ExportIssueFiles(parent string, s IssueExportSelection, v domain.Inspection) (IssueExport, error) {
	var result IssueExport
	if err := s.Validate(); err != nil {
		return result, err
	}
	if v.Thread != domain.Thread || v.Run != s.Run || v.Issue != s.Issue || v.Revision != s.Revision {
		return result, domain.BadArtifact
	}
	if v.Attempt != s.Attempt {
		return result, domain.WrongAttempt
	}
	if v.WriteState != "written" || len(v.File) == 0 || domain.Hash(v.File) != v.OutputHash {
		return result, domain.Pending
	}
	switch v.ActualPath {
	case domain.Report, domain.VersionFile(s.Run), domain.CodingFile(s.Run):
	default:
		return result, domain.BadArtifact
	}
	if v.RunState != "succeeded" || v.IssueState != "accepted" || v.AcceptedBy == "" || v.AcceptedBy != v.Spec.Acceptor {
		return result, domain.WrongState
	}
	if v.AcceptedHash != s.SHA256 || v.OutputHash != s.SHA256 || !domain.ValidDigest(v.InputHash) {
		return result, domain.BadArtifact
	}
	manifest, err := json.Marshal(issueExportManifest{domain.Thread, s.Run, s.Issue, s.Attempt, s.Revision, v.AcceptedBy, v.InputHash, v.OutputHash, len(v.File)})
	if err != nil {
		return result, err
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, member := range []struct {
		name string
		data []byte
	}{{"delivery.bin", v.File}, {"manifest.json", manifest}} {
		h := &zip.FileHeader{Name: member.name, Method: zip.Store}
		h.SetMode(0600)
		w, err := z.CreateHeader(h)
		if err != nil {
			return result, err
		}
		if _, err = w.Write(member.data); err != nil {
			return result, err
		}
	}
	if err = z.Close(); err != nil {
		return result, err
	}
	parent, err = issueExportAbsolutePath(parent)
	if err != nil {
		return result, err
	}
	dir, err := Open(parent)
	if err != nil {
		return result, err
	}
	defer dir.Close()
	name := fmt.Sprintf("bean-run-%d-%s.zip", s.Run, s.SHA256)
	return publishIssueExport(dir, parent, name, buf.Bytes(), dir.root.Sync)
}

func issueExportAbsolutePath(path string) (string, error) {
	if path == "" {
		return "", domain.Invalid
	}
	if path[0] != '/' {
		// The kernel must interpret each component, including .. after a symlink.
		cwd, err := unix.Getwd()
		if err != nil {
			return "", err
		}
		path = strings.TrimRight(cwd, "/") + "/" + path
	}
	if !utf8.ValidString(path) {
		return "", domain.Invalid
	}
	// A trailing slash can cause the kernel to follow the final symlink.
	// Preserve every interior component and let O_DIRECTORY enforce the type.
	path = strings.TrimRight(path, "/")
	if path == "" {
		return "/", nil
	}
	return path, nil
}

func publishIssueExport(h *Host, parent, name string, data []byte, syncDir func() error) (IssueExport, error) {
	var result IssueExport
	fd := int(h.root.Fd())
	var directory unix.Stat_t
	if err := unix.Fstat(fd, &directory); err != nil {
		return result, err
	}
	if directory.Uid != uint32(os.Geteuid()) || directory.Mode&0022 != 0 {
		return result, fmt.Errorf("output directory requires exclusive write access: %w", domain.Denied)
	}
	tmp := ".bean-export-" + rand.Text()
	n, err := unix.Openat(fd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return result, err
	}
	defer func() {
		if tmp != "" {
			_ = unix.Unlinkat(fd, tmp, 0)
		}
	}()
	f := os.NewFile(uintptr(n), "issue export stage")
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return IssueExport{}, err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return result, err
	}
	if closeErr != nil {
		return result, closeErr
	}
	if err = renameExclusive(fd, tmp, name); errors.Is(err, unix.EEXIST) {
		if err = unix.Unlinkat(fd, tmp, 0); err != nil {
			return result, err
		}
	} else if err != nil {
		return result, err
	}
	tmp = ""
	archive, identity, err := compareIssueExport(fd, name, data)
	if err != nil {
		return result, err
	}
	// Keep the synced inode open through revalidation so it cannot be reused.
	defer archive.Close()
	if err = archive.Sync(); err != nil {
		return result, err
	}
	syncErr := syncDir()

	// Even a partial receipt must point to the same checked and synced inode.
	current, err := Open(parent)
	if err != nil {
		return result, fmt.Errorf("output directory path could not be reopened: %w", domain.Changed)
	}
	defer current.Close()
	currentFD := int(current.root.Fd())
	var binding unix.Stat_t
	if unix.Fstat(currentFD, &binding) != nil || binding.Dev != directory.Dev || binding.Ino != directory.Ino {
		return result, fmt.Errorf("output directory path no longer identifies the publication directory: %w", domain.Changed)
	}
	final, finalIdentity, err := compareIssueExport(currentFD, name, data)
	if err != nil {
		return result, fmt.Errorf("archive at receipt path could not be revalidated: %w", err)
	}
	defer final.Close()
	if finalIdentity.Dev != identity.Dev || finalIdentity.Ino != identity.Ino {
		return result, fmt.Errorf("archive at receipt path no longer identifies the synced file: %w", domain.Changed)
	}

	result = IssueExport{File: strings.TrimRight(parent, "/") + "/" + name, Digest: domain.Hash(data)}
	if syncErr != nil {
		return result, fmt.Errorf("archive visible but durability not confirmed: sync output directory: %w", syncErr)
	}
	result.DurabilityConfirmed = true
	return result, nil
}

// compareIssueExport validates the opened file and returns it and its stat.
// On success, the caller owns the descriptor.
func compareIssueExport(dir int, name string, expected []byte) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, st, domain.Changed
	}
	f := os.NewFile(uintptr(fd), "existing issue export")
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size != int64(len(expected)) || st.Uid != uint32(os.Geteuid()) || st.Mode&0077 != 0 {
		_ = f.Close()
		return nil, st, domain.Changed
	}
	got, err := io.ReadAll(io.LimitReader(f, int64(len(expected))+1))
	if err != nil || !bytes.Equal(got, expected) {
		_ = f.Close()
		return nil, st, domain.Changed
	}
	return f, st, nil
}
