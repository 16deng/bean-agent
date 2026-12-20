package qbase

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// SliceUTF8Range selects either the complete file (when byteRange is nil) or an
// exact 0-based [start, end) UTF-8 byte slice on valid rune boundaries within the
// 8192-byte V2 project note limit. It never truncates silently.
func SliceUTF8Range(full []byte, byteRange *[2]int) ([]byte, error) {
	if len(full) == 0 {
		return nil, fmt.Errorf("source file is empty: %w", domain.Invalid)
	}
	if len(full) > MaxInspectSourceBytes {
		return nil, fmt.Errorf("source file exceeds %d-byte limit: %w", MaxInspectSourceBytes, domain.Invalid)
	}
	var selected []byte
	if byteRange == nil {
		if len(full) > domain.MaxProjectMarkdownBytes {
			return nil, fmt.Errorf("source file is %d bytes (limit %d); pass --start and --end to import a UTF-8 byte excerpt: %w",
				len(full), domain.MaxProjectMarkdownBytes, domain.Invalid)
		}
		selected = full
	} else {
		start, end := byteRange[0], byteRange[1]
		if start < 0 || start >= end || end > len(full) {
			return nil, fmt.Errorf("byte range [%d, %d) is out of bounds for %d-byte file: %w",
				start, end, len(full), domain.Invalid)
		}
		if end-start > domain.MaxProjectMarkdownBytes {
			return nil, fmt.Errorf("byte range [%d, %d) is %d bytes (limit %d): %w",
				start, end, end-start, domain.MaxProjectMarkdownBytes, domain.Invalid)
		}
		if !utf8.RuneStart(full[start]) || (end < len(full) && !utf8.RuneStart(full[end])) {
			return nil, fmt.Errorf("byte range [%d, %d) splits a multi-byte UTF-8 character: %w",
				start, end, domain.Invalid)
		}
		selected = full[start:end]
	}

	if !utf8.Valid(selected) || bytes.IndexByte(selected, 0) >= 0 || strings.TrimSpace(string(selected)) == "" {
		return nil, fmt.Errorf("selected bytes must be nonblank valid UTF-8 without NUL bytes: %w", domain.Invalid)
	}
	out := make([]byte, len(selected))
	copy(out, selected)
	return out, nil
}

// PrepareNoteImport reads a verified read-only source file from the vault,
// applies optional UTF-8 byte slicing, and builds a frozen WorkflowQBaseNoteImport
// carrying sanitized provenance without host absolute paths.
func (v *Vault) PrepareNoteImport(alias string, expectedVersion int, sourceRel, projectDir string, byteRange *[2]int) (domain.WorkflowQBaseNoteImport, error) {
	if !domain.ValidProjectMarkdownAlias(alias) || expectedVersion < 0 || expectedVersion >= domain.MaxProjectMarkdownVersion {
		return domain.WorkflowQBaseNoteImport{}, domain.Invalid
	}
	normRel, err := ValidateSourcePath(sourceRel)
	if err != nil {
		return domain.WorkflowQBaseNoteImport{}, err
	}
	if len(normRel) > domain.MaxQBaseRelPathBytes {
		return domain.WorkflowQBaseNoteImport{}, fmt.Errorf("source path exceeds %d bytes: %w", domain.MaxQBaseRelPathBytes, domain.Invalid)
	}

	var full []byte
	if projectDir != "" {
		full, err = v.ReadSource(normRel, projectDir, MaxInspectSourceBytes)
	} else {
		full, err = v.ReadSourceFile(normRel, MaxInspectSourceBytes)
	}
	if err != nil {
		return domain.WorkflowQBaseNoteImport{}, err
	}

	selected, err := SliceUTF8Range(full, byteRange)
	if err != nil {
		return domain.WorkflowQBaseNoteImport{}, err
	}

	exp := expectedVersion
	var rangeCopy *domain.QBaseByteRange
	if byteRange != nil {
		r := domain.QBaseByteRange(*byteRange)
		rangeCopy = &r
	}
	vaultName := v.Name()
	if strings.ContainsAny(vaultName, `/\`) {
		vaultName = ""
	}
	req := domain.WorkflowQBaseNoteImport{
		ProjectMarkdownSave: domain.ProjectMarkdownSave{
			Expected: &exp,
			Digest:   domain.Hash(selected),
			Content:  selected,
		},
		Source: domain.QBaseFileSource{
			Kind:         domain.QBaseFileSourceKind,
			VaultName:    vaultName,
			RelPath:      normRel,
			SourceSHA256: domain.Hash(full),
			RangeBytes:   rangeCopy,
		},
	}
	if err := req.Validate(alias); err != nil {
		return domain.WorkflowQBaseNoteImport{}, err
	}
	return req, nil
}
