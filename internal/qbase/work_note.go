package qbase

import (
	"bytes"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

const (
	WorkNoteExportSchema   = "bean.qbase.work_note/v1"
	NotesSubdir            = "notes"
	MaxWorkNoteExportBytes = 16 * 1024
)

// WorkNoteExportReceipt records an exclusive export of an owner-accepted V2
// work note into a qbase vault without exposing host absolute paths.
type WorkNoteExportReceipt struct {
	Schema         string `json:"schema"`
	VaultIdentity  string `json:"vault_identity"`
	Protocol       string `json:"protocol"`
	VaultName      string `json:"vault_name,omitempty"`
	ProjectID      string `json:"project_id"`
	DeliveryID     string `json:"delivery_id"`
	DeliveryDigest string `json:"delivery_digest"`
	RunID          string `json:"run_id"`
	NoteID         string `json:"note_id"`
	BodySHA256     string `json:"body_sha256"`
	RelPath        string `json:"rel_path"`
	FileSHA256     string `json:"file_sha256"`
	State          string `json:"state"`
	Fallback       bool   `json:"fallback,omitempty"`
}

// DefaultWorkNoteFilename derives the deterministic .md filename for a delivery ID.
func DefaultWorkNoteFilename(deliveryID string) (string, error) {
	if !domain.ValidRequestKey(deliveryID) {
		return "", domain.Invalid
	}
	return ValidateMarkdownFilename(deliveryID + ".md")
}

// RenderWorkNoteMarkdown formats a verified owner-accepted V2 work note with
// immutable YAML frontmatter provenance followed verbatim by the original UTF-8 body.
func RenderWorkNoteMarkdown(note domain.WorkflowWorkNote) ([]byte, error) {
	if err := note.Validate(note.ProjectID, note.DeliveryID, note.DeliveryDigest); err != nil {
		return nil, err
	}
	if !domain.ValidRequestKey(note.DeliveryID) || !domain.ValidRequestKey(note.NoteID) ||
		!utf8.ValidString(note.Body) || strings.IndexByte(note.Body, 0) >= 0 {
		return nil, domain.BadArtifact
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "---\n")
	fmt.Fprintf(&buf, "bean_schema: %s\n", WorkNoteExportSchema)
	fmt.Fprintf(&buf, "project_id: %s\n", note.ProjectID)
	fmt.Fprintf(&buf, "delivery_id: %s\n", note.DeliveryID)
	fmt.Fprintf(&buf, "delivery_digest: %s\n", note.DeliveryDigest)
	fmt.Fprintf(&buf, "run_id: %s\n", note.RunID)
	fmt.Fprintf(&buf, "note_id: %s\n", note.NoteID)
	fmt.Fprintf(&buf, "body_sha256: %s\n", note.BodySHA)
	fmt.Fprintf(&buf, "accepted_by: owner\n")
	fmt.Fprintf(&buf, "---\n\n")
	buf.WriteString(note.Body)
	if buf.Len() > MaxWorkNoteExportBytes {
		return nil, domain.Invalid
	}
	return buf.Bytes(), nil
}

// ExportWorkNote writes a verified owner-accepted V2 work note exclusively to
// <projectDir>/bean/notes/<filename> without overwriting differing user edits.
func (v *Vault) ExportWorkNote(projectDir, filename string, note domain.WorkflowWorkNote) (WorkNoteExportReceipt, error) {
	if _, err := ValidateProjectDir(projectDir); err != nil {
		return WorkNoteExportReceipt{}, err
	}
	var name string
	var err error
	if filename == "" {
		name, err = DefaultWorkNoteFilename(note.DeliveryID)
	} else {
		name, err = ValidateMarkdownFilename(filename)
	}
	if err != nil {
		return WorkNoteExportReceipt{}, err
	}
	rendered, err := RenderWorkNoteMarkdown(note)
	if err != nil {
		return WorkNoteExportReceipt{}, err
	}
	pub, err := v.PublishOutput(projectDir, NotesSubdir, name, rendered, MaxWorkNoteExportBytes)
	if err != nil {
		return WorkNoteExportReceipt{}, err
	}
	return WorkNoteExportReceipt{
		Schema:         WorkNoteExportSchema,
		VaultIdentity:  v.Identity(),
		Protocol:       v.Protocol(),
		VaultName:      v.Name(),
		ProjectID:      note.ProjectID,
		DeliveryID:     note.DeliveryID,
		DeliveryDigest: note.DeliveryDigest,
		RunID:          note.RunID,
		NoteID:         note.NoteID,
		BodySHA256:     note.BodySHA,
		RelPath:        path.Clean(pub.RelPath),
		FileSHA256:     pub.SHA256,
		State:          pub.State,
		Fallback:       pub.Fallback,
	}, nil
}
