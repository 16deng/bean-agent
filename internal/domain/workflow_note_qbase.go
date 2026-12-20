package domain

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	QBaseFileSourceKind    = "qbase_file"
	MaxQBaseVaultNameBytes = 128
	MaxQBaseRelPathBytes   = 512
	MaxQBaseSourceBytes    = 16 * 1024 * 1024
)

// QBaseByteRange is a strict 2-element [start, end) UTF-8 byte interval.
type QBaseByteRange [2]int

func (r *QBaseByteRange) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return Invalid
	}
	var elems []json.RawMessage
	if err := json.Unmarshal(trimmed, &elems); err != nil || len(elems) != 2 {
		return Invalid
	}
	var out QBaseByteRange
	for i, elem := range elems {
		raw := string(bytes.TrimSpace(elem))
		n, err := strconv.Atoi(raw)
		if err != nil || strconv.Itoa(n) != raw || n < 0 {
			return Invalid
		}
		out[i] = n
	}
	*r = out
	return nil
}

// QBaseFileSource records sanitized provenance for a V2 project note frozen from a local qbase file.
// Host absolute paths are never stored here.
type QBaseFileSource struct {
	Kind         string          `json:"kind"`
	VaultName    string          `json:"vault_name,omitempty"`
	RelPath      string          `json:"rel_path"`
	SourceSHA256 string          `json:"source_sha256"`
	RangeBytes   *QBaseByteRange `json:"range_bytes,omitempty"`
}

func validQBaseSourceRelPath(rel string) bool {
	if rel == "" || len(rel) > MaxQBaseRelPathBytes ||
		strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") || strings.ContainsRune(rel, '\\') {
		return false
	}
	if !utf8.ValidString(rel) || strings.IndexFunc(rel, unicode.IsControl) >= 0 {
		return false
	}
	parts := strings.Split(rel, "/")
	if len(parts) < 2 {
		return false
	}
	switch parts[0] {
	case "raw", "domains", "wiki", "projects":
	default:
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

func validQBaseVaultName(name string) bool {
	if len(name) > MaxQBaseVaultNameBytes || !utf8.ValidString(name) ||
		strings.IndexFunc(name, unicode.IsControl) >= 0 ||
		strings.ContainsAny(name, `/\`) {
		return false
	}
	return true
}

// ValidateMetadata checks the structural integrity of a qbase source record.
func (s QBaseFileSource) ValidateMetadata() error {
	if s.Kind != QBaseFileSourceKind || !validQBaseVaultName(s.VaultName) ||
		!validQBaseSourceRelPath(s.RelPath) || !ValidDigest(s.SourceSHA256) {
		return Invalid
	}
	if s.RangeBytes != nil {
		start, end := s.RangeBytes[0], s.RangeBytes[1]
		if start < 0 || start >= end || end > MaxQBaseSourceBytes || end-start > MaxProjectMarkdownBytes {
			return Invalid
		}
	}
	return nil
}

// Validate checks that the qbase source record is consistent with the frozen note content.
func (s QBaseFileSource) Validate(content []byte) error {
	if err := s.ValidateMetadata(); err != nil {
		return err
	}
	if s.RangeBytes == nil {
		if Hash(content) != s.SourceSHA256 {
			return Invalid
		}
		return nil
	}
	start, end := s.RangeBytes[0], s.RangeBytes[1]
	if end-start != len(content) {
		return Invalid
	}
	return nil
}

// WorkflowQBaseNoteImport publishes a frozen V2 project note with sanitized qbase provenance.
type WorkflowQBaseNoteImport struct {
	ProjectMarkdownSave
	Source QBaseFileSource `json:"source"`
}

func (v WorkflowQBaseNoteImport) Validate(alias string) error {
	if err := v.ProjectMarkdownSave.Validate(alias); err != nil {
		return err
	}
	if bytes.IndexByte(v.Content, 0) >= 0 {
		return Invalid
	}
	return v.Source.Validate(v.Content)
}

// WorkflowNoteQBaseOrigin is the receipt and provenance returned for a qbase-imported V2 note version.
type WorkflowNoteQBaseOrigin struct {
	ProjectMarkdownReceipt
	Source QBaseFileSource `json:"source"`
}

func (v WorkflowNoteQBaseOrigin) Validate() error {
	if err := v.ProjectMarkdownReceipt.Validate(); err != nil {
		return err
	}
	return v.Source.ValidateMetadata()
}
