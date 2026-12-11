// Package inputbundle verifies selected files before a worker uses their bytes.
// The caller supplies an already authorized selection independently of the
// transfer. Verification is in-memory. The caller handles host filesystem semantics.
package inputbundle

import (
	"bytes"
	"fmt"
	"io/fs"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

// SelectedFile names an approved project-relative file and its expected digest.
type SelectedFile struct {
	Path   string
	SHA256 string
}

// File carries one received file. A present empty file has non-nil, empty Data.
type File struct {
	Path string
	Data []byte
}

// Verify returns an owned copy of every file, keyed by its exact selected path.
// Order is irrelevant. A missing file, unselected file, duplicate, or mismatch
// invalidates the entire bundle. No partial result is returned.
func Verify(selected []SelectedFile, received []File) (map[string][]byte, error) {
	if len(selected) == 0 {
		return nil, fmt.Errorf("%w: empty file selection", domain.Invalid)
	}
	expected := make(map[string]string, len(selected))
	for _, f := range selected {
		if !validPath(f.Path) || !domain.ValidDigest(f.SHA256) {
			return nil, fmt.Errorf("%w: invalid selected path or digest for %q", domain.Invalid, f.Path)
		}
		if _, ok := expected[f.Path]; ok {
			return nil, fmt.Errorf("%w: duplicate selected file %q", domain.Invalid, f.Path)
		}
		expected[f.Path] = f.SHA256
	}
	for _, f := range selected {
		for i := range len(f.Path) {
			if f.Path[i] == '/' {
				if _, ok := expected[f.Path[:i]]; ok {
					return nil, fmt.Errorf("%w: selected file %q is also a directory", domain.Invalid, f.Path[:i])
				}
			}
		}
	}

	verified := make(map[string][]byte, len(selected))
	for _, f := range received {
		want, ok := expected[f.Path]
		if !ok {
			return nil, fmt.Errorf("%w: unselected file %q", domain.Denied, f.Path)
		}
		if _, ok := verified[f.Path]; ok {
			return nil, fmt.Errorf("%w: duplicate received file %q", domain.Invalid, f.Path)
		}
		if f.Data == nil {
			return nil, fmt.Errorf("%w: absent bytes for %q", domain.Missing, f.Path)
		}
		data := bytes.Clone(f.Data)
		if domain.Hash(data) != want {
			return nil, fmt.Errorf("%w: digest mismatch for %q", domain.BadArtifact, f.Path)
		}
		verified[f.Path] = data
	}
	if len(verified) != len(selected) {
		for _, f := range selected {
			if _, ok := verified[f.Path]; !ok {
				return nil, fmt.Errorf("%w: missing file %q", domain.Missing, f.Path)
			}
		}
	}
	return verified, nil
}

// Paths use a slash-separated UTF-8 spelling on every host. Never normalize
// a wire name into an approved one. Reject backslashes and drive prefixes.
func validPath(name string) bool {
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\\x00") {
		return false
	}
	drive := len(name) >= 2 && name[1] == ':' &&
		(('a' <= name[0] && name[0] <= 'z') || ('A' <= name[0] && name[0] <= 'Z'))
	return !drive
}
