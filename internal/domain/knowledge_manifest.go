package domain

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

type KnowledgeChoice struct {
	ProjectMarkdownReceipt
	Reason string `json:"reason"`
}

func (c KnowledgeChoice) valid() bool {
	return c.ProjectMarkdownReceipt.Validate() == nil && len(c.Reason) <= 256 && utf8.ValidString(c.Reason) &&
		strings.TrimSpace(c.Reason) != "" && strings.IndexFunc(c.Reason, unicode.IsControl) < 0
}

type KnowledgePairDraft struct {
	Acceptor    string            `json:"acceptor"`
	Reviewer    string            `json:"reviewer,omitempty"`
	BudgetBytes int               `json:"budget_bytes"`
	Choices     []KnowledgeChoice `json:"choices"`
}

func (d KnowledgePairDraft) Validate() error {
	spec := CodingSpec(d.Acceptor)
	spec.Reviewer = d.Reviewer
	if d.BudgetBytes < 1 || d.BudgetBytes > MaxKnowledgeBytes || len(d.Choices) != 2 || spec.Validate() != nil ||
		!d.Choices[0].valid() || !d.Choices[1].valid() || d.Choices[0].Alias == d.Choices[1].Alias {
		return Invalid
	}
	return nil
}

type KnowledgeEntry struct {
	KnowledgeChoice
	TitleHash   string `json:"title_sha256"`
	SummaryHash string `json:"summary_sha256,omitempty"`
}

func (e KnowledgeEntry) LayerHash(level string) string {
	switch level {
	case "title":
		return e.TitleHash
	case "summary":
		return e.SummaryHash
	case "full":
		return e.Digest
	default:
		return ""
	}
}

// The order, source identities, reasons, layer fingerprints, and shared
// budget are part of the scope digest approved by the owner.
type KnowledgeManifest struct {
	BudgetBytes int              `json:"budget_bytes"`
	Entries     []KnowledgeEntry `json:"entries"`
}

func (m KnowledgeManifest) Digest() string {
	b, _ := json.Marshal(m)
	return Hash(b)
}

func (m *KnowledgeManifest) Matches(hash string) bool {
	if m == nil {
		return hash == ""
	}
	if len(m.Entries) != 2 || m.BudgetBytes < 1 || m.BudgetBytes > MaxKnowledgeBytes || m.Entries[0].Alias == m.Entries[1].Alias {
		return false
	}
	for _, e := range m.Entries {
		if !e.KnowledgeChoice.valid() || !ValidDigest(e.TitleHash) || (e.SummaryHash != "" && !ValidDigest(e.SummaryHash)) {
			return false
		}
	}
	return m.Digest() == hash
}

func (m KnowledgeManifest) Entry(alias string) (KnowledgeEntry, bool) {
	for _, e := range m.Entries {
		if e.Alias == alias {
			return e, true
		}
	}
	return KnowledgeEntry{}, false
}
