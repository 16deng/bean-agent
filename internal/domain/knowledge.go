package domain

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// One explicitly selected UTF-8 reference. Its exact bytes are part of the
// approval through Spec.KnowledgeHash. Never read a path supplied by the server.
const MaxKnowledgeBytes = 8192

type KnowledgeRead struct {
	Run     int    `json:"run_id"`
	Attempt string `json:"attempt_id"`
	Hash    string `json:"knowledge_sha256"`
	Text    string `json:"text"`
}

// Wire carries the exact source bytes across JSON without Unicode replacement.
func (v KnowledgeRead) Wire() map[string]any {
	return map[string]any{"run_id": v.Run, "attempt_id": v.Attempt, "knowledge_sha256": v.Hash, "content": []byte(v.Text)}
}

type DraftInput struct {
	Spec
	KnowledgeBytes []byte `json:"knowledge_bytes,omitempty"`
}

func (d DraftInput) Validate() error {
	if d.ManifestHash != "" {
		return Invalid
	}
	if err := d.Spec.Validate(); err != nil {
		return err
	}
	if d.KnowledgeHash == "" && len(d.KnowledgeBytes) == 0 {
		return nil
	}
	b := d.KnowledgeBytes
	if len(b) == 0 || len(b) > MaxKnowledgeBytes || !utf8.Valid(b) || strings.TrimSpace(string(b)) == "" ||
		strings.IndexFunc(string(b), func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' }) >= 0 ||
		Hash(b) != d.KnowledgeHash {
		return Invalid
	}
	return nil
}
