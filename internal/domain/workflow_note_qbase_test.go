package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestQBaseByteRangeUnmarshalStrict(t *testing.T) {
	var r QBaseByteRange
	if err := json.Unmarshal([]byte(`[0, 42]`), &r); err != nil || r != (QBaseByteRange{0, 42}) {
		t.Fatalf("valid range unmarshal = (%v, %v)", r, err)
	}
	for _, raw := range []string{
		`[]`,
		`[0]`,
		`[0, 1, 2]`,
		`[-1, 5]`,
		`[0, 1.5]`,
		`[0, "5"]`,
		`[0, null]`,
		`[00, 5]`,
		`{"a":1}`,
		`null`,
	} {
		var bad QBaseByteRange
		if err := json.Unmarshal([]byte(raw), &bad); err == nil {
			t.Fatalf("expected error for %s, got %v", raw, bad)
		}
	}
}

func TestWorkflowQBaseNoteImportValidation(t *testing.T) {
	content := []byte("# Month Rules\n\nUse Asia/Shanghai.\n")
	exp := 0
	valid := WorkflowQBaseNoteImport{
		ProjectMarkdownSave: ProjectMarkdownSave{
			Expected: &exp,
			Digest:   Hash(content),
			Content:  content,
		},
		Source: QBaseFileSource{
			Kind:         QBaseFileSourceKind,
			VaultName:    "my-qbase",
			RelPath:      "wiki/month-rules.md",
			SourceSHA256: Hash(content),
		},
	}
	if err := valid.Validate("rules"); err != nil {
		t.Fatalf("valid import rejected: %v", err)
	}

	// Range slice matches len(content) with a different full-file SHA-256.
	sliced := valid
	rng := QBaseByteRange{10, 10 + len(content)}
	sliced.Source.RangeBytes = &rng
	sliced.Source.SourceSHA256 = Hash([]byte("full file bytes"))
	if err := sliced.Validate("rules"); err != nil {
		t.Fatalf("valid sliced import rejected: %v", err)
	}

	cases := []struct {
		name string
		edit func(*WorkflowQBaseNoteImport)
	}{
		{"wrong_kind", func(v *WorkflowQBaseNoteImport) { v.Source.Kind = "other" }},
		{"vault_name_slash", func(v *WorkflowQBaseNoteImport) { v.Source.VaultName = "/tmp/vault" }},
		{"vault_name_backslash", func(v *WorkflowQBaseNoteImport) { v.Source.VaultName = `C:\vault` }},
		{"vault_name_too_long", func(v *WorkflowQBaseNoteImport) { v.Source.VaultName = strings.Repeat("a", MaxQBaseVaultNameBytes+1) }},
		{"forbidden_works", func(v *WorkflowQBaseNoteImport) { v.Source.RelPath = "works/draft.md" }},
		{"forbidden_daily", func(v *WorkflowQBaseNoteImport) { v.Source.RelPath = "daily/today.md" }},
		{"forbidden_inbox", func(v *WorkflowQBaseNoteImport) { v.Source.RelPath = "inbox/todo.md" }},
		{"forbidden_qbase", func(v *WorkflowQBaseNoteImport) { v.Source.RelPath = ".qbase/config.yaml" }},
		{"traversal_rel_path", func(v *WorkflowQBaseNoteImport) { v.Source.RelPath = "wiki/../works/a.md" }},
		{"root_file_rel_path", func(v *WorkflowQBaseNoteImport) { v.Source.RelPath = "README.md" }},
		{"rel_path_too_long", func(v *WorkflowQBaseNoteImport) {
			v.Source.RelPath = "wiki/" + strings.Repeat("a", MaxQBaseRelPathBytes)
		}},
		{"full_file_hash_mismatch", func(v *WorkflowQBaseNoteImport) { v.Source.SourceSHA256 = Hash([]byte("other")) }},
		{"range_length_mismatch", func(v *WorkflowQBaseNoteImport) {
			r := QBaseByteRange{0, len(content) + 1}
			v.Source.RangeBytes = &r
		}},
		{"range_inverted", func(v *WorkflowQBaseNoteImport) {
			r := QBaseByteRange{10, 5}
			v.Source.RangeBytes = &r
		}},
		{"embedded_nul", func(v *WorkflowQBaseNoteImport) {
			b := []byte("hi\x00there")
			v.Content = b
			v.Digest = Hash(b)
			v.Source.SourceSHA256 = Hash(b)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			candidate := valid
			tc.edit(&candidate)
			if err := candidate.Validate("rules"); err != Invalid {
				t.Fatalf("%s: got %v, want Invalid", tc.name, err)
			}
		})
	}
}
