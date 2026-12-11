package inputbundle

import (
	"errors"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

const (
	CodingSuitePath    = "ledger/range_test.go"
	MaxCodingInputJSON = 16 * 1024
)

// CodingManifest comes from the control service. The transfer carries no digests.
type CodingManifest struct {
	Run     int              `json:"run_id"`
	Attempt string           `json:"attempt_id"`
	Files   [2]CodingFileRef `json:"files"`
}

type CodingFileRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type CodingPayload struct {
	Run     int          `json:"run_id"`
	Attempt string       `json:"attempt_id"`
	Files   []CodingFile `json:"files"`
}

type CodingFile struct {
	Path string `json:"path"`
	Data []byte `json:"data"`
}

// Verify binds the complete transfer to the two files authorized for this attempt.
func (m CodingManifest) Verify(payload CodingPayload) (CodingPayload, error) {
	sourcePath, suitePath := m.Files[0].Path, m.Files[1].Path
	if sourcePath == CodingSuitePath {
		sourcePath, suitePath = suitePath, sourcePath
	}
	if m.Run != payload.Run || m.Attempt != payload.Attempt ||
		sourcePath != coding.Path || suitePath != CodingSuitePath {
		return CodingPayload{}, domain.BadArtifact
	}
	selected := make([]SelectedFile, len(m.Files))
	for i, file := range m.Files {
		selected[i] = SelectedFile{Path: file.Path, SHA256: file.SHA256}
	}
	received := make([]File, len(payload.Files))
	for i, file := range payload.Files {
		received[i] = File{Path: file.Path, Data: file.Data}
	}
	verified, err := Verify(selected, received)
	if err != nil {
		// Report the failure code without echoing untrusted filenames.
		var fault domain.Fault
		if errors.As(err, &fault) {
			return CodingPayload{}, fault
		}
		return CodingPayload{}, err
	}
	out := CodingPayload{Run: m.Run, Attempt: m.Attempt, Files: make([]CodingFile, len(m.Files))}
	for i, file := range m.Files {
		out.Files[i] = CodingFile{Path: file.Path, Data: verified[file.Path]}
	}
	return out, nil
}
