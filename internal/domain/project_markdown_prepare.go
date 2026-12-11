package domain

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

type ProjectMarkdownPreparation struct {
	Title   string              `json:"title"`
	Sources []WorkNoteSelection `json:"sources"`
}

func (r ProjectMarkdownPreparation) Validate() error {
	if len(r.Title) > 256 || !utf8.ValidString(r.Title) || !readableMarkdownText(r.Title) || strings.IndexFunc(r.Title, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) >= 0 {
		return Invalid
	}
	return ValidateProjectMarkdownSources(r.Sources)
}

type PreparedProjectMarkdown struct {
	Content []byte        `json:"content"`
	Digest  string        `json:"sha256"`
	Sources []WorkNoteRef `json:"sources"`
}

func (p PreparedProjectMarkdown) Validate() error {
	if !validProjectMarkdown(p.Content, p.Digest) {
		return Invalid
	}
	return validateProjectMarkdownWorkRefs(p.Sources)
}

// BuildProjectMarkdownDraft uses the existing extractive layers and leaves
// space for every selected source, even when one record has a long summary.
func BuildProjectMarkdownDraft(req ProjectMarkdownPreparation, notes []WorkNote) (PreparedProjectMarkdown, error) {
	if req.Validate() != nil || len(notes) != len(req.Sources) {
		return PreparedProjectMarkdown{}, Invalid
	}
	var title strings.Builder
	for _, r := range strings.TrimSpace(req.Title) {
		if r <= unicode.MaxASCII && (unicode.IsPunct(r) || unicode.IsSymbol(r)) {
			title.WriteByte('\\')
		}
		title.WriteRune(r)
	}
	content := fmt.Appendf(nil, "# %s\n\n", title.String())
	citations := []byte("\n## Sources\n\n")
	refs := make([]WorkNoteRef, 0, len(notes))
	labels := make([]string, len(notes))
	labelBytes := 0
	for i, note := range notes {
		if note.Validate() != nil || !req.Sources[i].Matches(note.WorkNoteRef) {
			return PreparedProjectMarkdown{}, Invalid
		}
		refs = append(refs, note.WorkNoteRef)
		labels[i] = fmt.Sprintf("    Note %d. ", i+1)
		labelBytes += len(labels[i]) + 1
		citations = fmt.Appendf(citations, "- Note %d · Issue %d · Run %d · Attempt `%s` · Work note %d · SHA-256 `%s`\n",
			i+1, note.Issue, note.Run, note.Attempt, note.ID, note.Digest)
	}
	const ellipsis = "…"
	remaining := MaxProjectMarkdownBytes - len(content) - len(citations) - labelBytes
	if remaining < len(notes)*len(ellipsis) {
		return PreparedProjectMarkdown{}, KnowledgeBudget
	}
	for i, note := range notes {
		text, err := workNoteExcerpt(note)
		if err != nil {
			return PreparedProjectMarkdown{}, err
		}
		limit := remaining / (len(notes) - i)
		if len(text) > limit {
			end := limit - len(ellipsis)
			for end > 0 && !utf8.RuneStart(text[end]) {
				end--
			}
			text = strings.TrimSpace(text[:end]) + ellipsis
		}
		content = fmt.Appendf(content, "%s%s\n", labels[i], text)
		remaining -= len(text)
	}
	content = append(content, citations...)
	return PreparedProjectMarkdown{Content: content, Digest: Hash(content), Sources: refs}, nil
}

func workNoteExcerpt(note WorkNote) (string, error) {
	reading := KnowledgeRead{Text: string(note.Markdown)}
	for _, level := range []string{"summary", "title"} {
		layer, err := reading.Layer(level, MaxKnowledgeBytes)
		if err == Missing {
			continue
		}
		if err != nil {
			return "", err
		}
		// Keep the excerpt on one literal Markdown line.
		text := strings.Join(strings.FieldsFunc(layer.Text, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}), " ")
		if readableMarkdownText(text) {
			return text, nil
		}
	}
	return "No readable excerpt", nil
}

func readableMarkdownText(text string) bool {
	return strings.IndexFunc(text, func(r rune) bool {
		// Marks and format characters can accompany readable text, but a
		// variation selector or blank braille cell alone supplies no excerpt.
		if r == '\u2800' || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) {
			return false
		}
		return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
	}) >= 0
}
