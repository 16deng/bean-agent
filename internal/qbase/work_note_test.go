//go:build linux || darwin

package qbase

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func sampleAcceptedWorkNote(body string) domain.WorkflowWorkNote {
	comp := domain.WorkflowExecuteCompletion{
		RunID:    "run_ledger_01",
		WorkNote: body,
	}
	deliveryID, noteID := comp.EvidenceIDs()
	return domain.WorkflowWorkNote{
		ProjectID:      "proj_ledger",
		DeliveryID:     deliveryID,
		DeliveryDigest: domain.Hash([]byte("delivery:" + deliveryID + ":" + body)),
		NoteID:         noteID,
		RunID:          comp.RunID,
		Body:           body,
		BodySHA:        domain.Hash([]byte(body)),
	}
}

func TestRenderWorkNoteMarkdown(t *testing.T) {
	body := "# 人工已签收 🧪\r\n\r\n---\r\n 保留首尾空格与精确 CRLF  "
	note := sampleAcceptedWorkNote(body)

	rendered, err := RenderWorkNoteMarkdown(note)
	if err != nil {
		t.Fatalf("RenderWorkNoteMarkdown: %v", err)
	}

	const sep = "\n---\n\n"
	idx := strings.Index(string(rendered), sep)
	if idx < 0 || !strings.HasPrefix(string(rendered), "---\n") {
		t.Fatalf("missing YAML frontmatter framing: %q", rendered)
	}
	header := string(rendered[:idx])
	gotBody := string(rendered[idx+len(sep):])
	if gotBody != body {
		t.Fatalf("body mismatch: got %q, want %q", gotBody, body)
	}
	if domain.Hash([]byte(gotBody)) != note.BodySHA {
		t.Fatalf("recovered body SHA mismatch")
	}
	for _, wantLine := range []string{
		"bean_schema: " + WorkNoteExportSchema,
		"project_id: " + note.ProjectID,
		"delivery_id: " + note.DeliveryID,
		"delivery_digest: " + note.DeliveryDigest,
		"run_id: " + note.RunID,
		"note_id: " + note.NoteID,
		"body_sha256: " + note.BodySHA,
		"accepted_by: owner",
	} {
		if !strings.Contains(header, wantLine) {
			t.Fatalf("frontmatter missing %q:\n%s", wantLine, header)
		}
	}

	// Reject tampered digest, mismatched note ID, empty body, and oversized body.
	tampered := note
	tampered.BodySHA = strings.Repeat("0", 64)
	if _, err := RenderWorkNoteMarkdown(tampered); !errors.Is(err, domain.BadArtifact) {
		t.Fatalf("tampered BodySHA err = %v, want domain.BadArtifact", err)
	}

	badNoteID := note
	badNoteID.NoteID = "work_note_wrong"
	if _, err := RenderWorkNoteMarkdown(badNoteID); !errors.Is(err, domain.BadArtifact) {
		t.Fatalf("bad NoteID err = %v, want domain.BadArtifact", err)
	}

	emptyBody := sampleAcceptedWorkNote("")
	if _, err := RenderWorkNoteMarkdown(emptyBody); !errors.Is(err, domain.BadArtifact) {
		t.Fatalf("empty body err = %v, want domain.BadArtifact", err)
	}

	oversized := sampleAcceptedWorkNote(strings.Repeat("a", domain.MaxProjectMarkdownBytes+1))
	if _, err := RenderWorkNoteMarkdown(oversized); !errors.Is(err, domain.BadArtifact) {
		t.Fatalf("oversized body err = %v, want domain.BadArtifact", err)
	}
}

func TestVaultExportWorkNoteLifecycleAndBoundaries(t *testing.T) {
	vaultRoot := makeSyntheticVault(t, true)
	v, err := Open(vaultRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()

	note := sampleAcceptedWorkNote("# 结算边界核对\r\n\r\n确认月初归入本月。\r\n")
	wantBytes, err := RenderWorkNoteMarkdown(note)
	if err != nil {
		t.Fatal(err)
	}
	wantFileSHA := domain.Hash(wantBytes)

	// 1. Default filename export succeeds exclusively.
	r1, err := v.ExportWorkNote("projects/ledger", "", note)
	if err != nil {
		t.Fatalf("first ExportWorkNote: %v", err)
	}
	wantRel := "projects/ledger/bean/notes/" + note.DeliveryID + ".md"
	if r1.Schema != WorkNoteExportSchema || r1.Protocol != ProtocolV0 || r1.VaultName != "ledger-vault" ||
		r1.ProjectID != note.ProjectID || r1.DeliveryID != note.DeliveryID ||
		r1.DeliveryDigest != note.DeliveryDigest || r1.RunID != note.RunID ||
		r1.NoteID != note.NoteID || r1.BodySHA256 != note.BodySHA ||
		r1.RelPath != wantRel || r1.FileSHA256 != wantFileSHA ||
		r1.State != "written" || r1.Fallback {
		t.Fatalf("unexpected first export receipt: %+v", r1)
	}
	diskBytes, err := os.ReadFile(filepath.Join(vaultRoot, wantRel))
	if err != nil || !bytes.Equal(diskBytes, wantBytes) {
		t.Fatalf("exported file bytes mismatch: err=%v", err)
	}

	// 2. Repeat export is idempotent.
	r2, err := v.ExportWorkNote("projects/ledger", "", note)
	if err != nil || r2.State != "existing" || r2.Fallback || r2.RelPath != wantRel {
		t.Fatalf("repeat export receipt = %+v err=%v", r2, err)
	}

	// 3. User edits exported file -> preserve user file and write deterministic fallback.
	userEdit := []byte("# Manual Annotation\n\nDo not overwrite.\n")
	primaryAbs := filepath.Join(vaultRoot, wantRel)
	if err := os.WriteFile(primaryAbs, userEdit, 0600); err != nil {
		t.Fatal(err)
	}
	r3, err := v.ExportWorkNote("projects/ledger", "", note)
	if err != nil {
		t.Fatalf("fallback ExportWorkNote: %v", err)
	}
	wantBackupName, err := FallbackMarkdownName(note.DeliveryID+".md", wantFileSHA)
	if err != nil {
		t.Fatal(err)
	}
	wantBackupRel := "projects/ledger/bean/notes/" + wantBackupName
	if r3.RelPath != wantBackupRel || r3.State != "written" || !r3.Fallback || r3.FileSHA256 != wantFileSHA {
		t.Fatalf("unexpected fallback receipt: %+v", r3)
	}
	if got, _ := os.ReadFile(primaryAbs); !bytes.Equal(got, userEdit) {
		t.Fatalf("user file overwritten")
	}
	if got, _ := os.ReadFile(filepath.Join(vaultRoot, wantBackupRel)); !bytes.Equal(got, wantBytes) {
		t.Fatalf("backup bytes mismatch")
	}

	// 4. Both primary and fallback modified -> preserve both, return ErrFileConflict.
	backupEdit := []byte("# Edited Backup\n")
	if err := os.WriteFile(filepath.Join(vaultRoot, wantBackupRel), backupEdit, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := v.ExportWorkNote("projects/ledger", "", note); !errors.Is(err, ErrFileConflict) {
		t.Fatalf("double conflict err = %v, want ErrFileConflict", err)
	}
	if got, _ := os.ReadFile(primaryAbs); !bytes.Equal(got, userEdit) {
		t.Fatalf("primary altered on double conflict")
	}
	if got, _ := os.ReadFile(filepath.Join(vaultRoot, wantBackupRel)); !bytes.Equal(got, backupEdit) {
		t.Fatalf("backup altered on double conflict")
	}

	// 5. Custom filename works.
	rCustom, err := v.ExportWorkNote("projects/ledger", "march-findings.md", note)
	if err != nil || rCustom.RelPath != "projects/ledger/bean/notes/march-findings.md" || rCustom.State != "written" {
		t.Fatalf("custom name receipt = %+v err=%v", rCustom, err)
	}

	// 6. Forbidden project-dir and symlinked notes subdir are denied.
	for _, badDir := range []string{"raw/samples", "works/book", "daily/2026", "inbox/todo", ".qbase/data", "assets/blobs", "."} {
		if _, err := v.ExportWorkNote(badDir, "", note); !errors.Is(err, domain.Denied) {
			t.Fatalf("ExportWorkNote(%q) err = %v, want domain.Denied", badDir, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(vaultRoot, "projects/hijack/bean"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(vaultRoot, "works"), filepath.Join(vaultRoot, "projects/hijack/bean/notes")); err != nil {
		t.Fatal(err)
	}
	if err := v.CheckOutputSubdir("projects/hijack", NotesSubdir); !errors.Is(err, domain.Denied) {
		t.Fatalf("CheckOutputSubdir symlink notes err = %v, want domain.Denied", err)
	}
	if _, err := v.ExportWorkNote("projects/hijack", "", note); !errors.Is(err, domain.Denied) {
		t.Fatalf("ExportWorkNote symlink notes err = %v, want domain.Denied", err)
	}
}
