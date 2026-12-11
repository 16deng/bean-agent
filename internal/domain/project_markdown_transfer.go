package domain

import (
	"fmt"
	"regexp"
)

var markdownProjectID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`)

// ProjectMarkdownSpan uses zero-based, half-open UTF-8 byte offsets.
type ProjectMarkdownSpan struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

func (s ProjectMarkdownSpan) Validate() error {
	if s.Start < 0 || s.End <= s.Start || s.End > MaxProjectMarkdownBytes {
		return Invalid
	}
	return nil
}

type ProjectMarkdownOrigin struct {
	ProjectID string                 `json:"project_id"`
	Note      ProjectMarkdownReceipt `json:"note"`
	Span      ProjectMarkdownSpan    `json:"span"`
}

func (o ProjectMarkdownOrigin) valid() bool {
	return markdownProjectID.MatchString(o.ProjectID) && o.Note.Validate() == nil && o.Span.Validate() == nil
}

func (o ProjectMarkdownOrigin) exportDigest(contentDigest string) string {
	return Hash(fmt.Appendf(nil, "bean-project-markdown-export-v1\n%s\n%s\n%d\n%s\n%d\n%d\n%s\n",
		o.ProjectID, o.Note.Alias, o.Note.Version, o.Note.Digest, o.Span.Start, o.Span.End, contentDigest))
}

type ProjectMarkdownExport struct {
	Origin  ProjectMarkdownOrigin `json:"origin"`
	Digest  string                `json:"export_sha256"`
	Content []byte                `json:"content"`
}

func (e ProjectMarkdownExport) Validate() error {
	digest := Hash(e.Content)
	if !e.Origin.valid() || len(e.Content) != e.Origin.Span.End-e.Origin.Span.Start ||
		!validProjectMarkdown(e.Content, digest) || e.Digest != e.Origin.exportDigest(digest) {
		return Invalid
	}
	return nil
}

func (e ProjectMarkdownExport) Matches(note ProjectMarkdownReceipt, span *ProjectMarkdownSpan) bool {
	if e.Validate() != nil || e.Origin.Note != note {
		return false
	}
	if span != nil {
		return e.Origin.Span == *span
	}
	return e.Origin.Span.Start == 0 && Hash(e.Content) == note.Digest
}

func ExportProjectMarkdown(projectID string, doc ProjectMarkdown, span *ProjectMarkdownSpan) (ProjectMarkdownExport, error) {
	selected := ProjectMarkdownSpan{End: len(doc.Content)}
	if span != nil {
		selected = *span
	}
	if doc.Validate() != nil || selected.Validate() != nil || selected.End > len(doc.Content) {
		return ProjectMarkdownExport{}, Invalid
	}
	result := ProjectMarkdownExport{
		Origin:  ProjectMarkdownOrigin{ProjectID: projectID, Note: doc.ProjectMarkdownReceipt, Span: selected},
		Content: doc.Content[selected.Start:selected.End],
	}
	result.Digest = result.Origin.exportDigest(Hash(result.Content))
	if err := result.Validate(); err != nil {
		return ProjectMarkdownExport{}, err
	}
	return result, nil
}

type ProjectMarkdownImport struct {
	Expected *int                  `json:"expected_version"`
	Export   ProjectMarkdownExport `json:"export"`
}

func (i ProjectMarkdownImport) Save(alias string) (ProjectMarkdownSave, error) {
	save := ProjectMarkdownSave{Expected: i.Expected, Digest: Hash(i.Export.Content), Content: i.Export.Content}
	if save.Validate(alias) != nil || i.Export.Validate() != nil {
		return ProjectMarkdownSave{}, Invalid
	}
	return save, nil
}

type ImportedProjectMarkdown struct {
	ProjectMarkdownReceipt
	Origin       ProjectMarkdownOrigin `json:"origin"`
	ExportDigest string                `json:"export_sha256"`
}

func (r ImportedProjectMarkdown) Validate() error {
	if r.ProjectMarkdownReceipt.Validate() != nil || !r.Origin.valid() || r.ExportDigest != r.Origin.exportDigest(r.Digest) {
		return Invalid
	}
	return nil
}
