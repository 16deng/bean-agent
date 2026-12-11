package domain

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxProjectMarkdownBytes   = 8192
	MaxProjectMarkdownVersion = 2147483647
	MaxProjectMarkdownSources = 16
)

var projectMarkdownAlias = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

func ValidProjectMarkdownAlias(alias string) bool {
	return projectMarkdownAlias.MatchString(alias)
}

type ProjectMarkdownSave struct {
	Expected *int   `json:"expected_version"`
	Digest   string `json:"sha256"`
	Content  []byte `json:"content"`
}

func (v ProjectMarkdownSave) Validate(alias string) error {
	if !ValidProjectMarkdownAlias(alias) || v.Expected == nil || *v.Expected < 0 || *v.Expected >= MaxProjectMarkdownVersion || !validProjectMarkdown(v.Content, v.Digest) {
		return Invalid
	}
	return nil
}

type ProjectMarkdownReceipt struct {
	Alias   string `json:"alias"`
	Version int    `json:"version"`
	Digest  string `json:"sha256"`
}

func (v ProjectMarkdownReceipt) Validate() error {
	if !ValidProjectMarkdownAlias(v.Alias) || v.Version < 1 || v.Version > MaxProjectMarkdownVersion || !ValidDigest(v.Digest) {
		return Invalid
	}
	return nil
}

type ProjectMarkdownCuration struct {
	ProjectMarkdownSave
	Source WorkNoteSelection `json:"source"`
}

func (v ProjectMarkdownCuration) Validate(alias string) error {
	if err := v.ProjectMarkdownSave.Validate(alias); err != nil {
		return err
	}
	return v.Source.Validate()
}

type CuratedProjectMarkdown struct {
	ProjectMarkdownReceipt
	Source WorkNoteRef `json:"source"`
}

func (v CuratedProjectMarkdown) Validate() error {
	if err := v.ProjectMarkdownReceipt.Validate(); err != nil {
		return err
	}
	return v.Source.Validate()
}

type ProjectMarkdownMultiCuration struct {
	ProjectMarkdownSave
	Sources []WorkNoteSelection `json:"sources"`
}

func (v ProjectMarkdownMultiCuration) Validate(alias string) error {
	if err := v.ProjectMarkdownSave.Validate(alias); err != nil {
		return err
	}
	return ValidateProjectMarkdownSources(v.Sources)
}

func ValidateProjectMarkdownSources(sources []WorkNoteSelection) error {
	if len(sources) == 0 || len(sources) > MaxProjectMarkdownSources {
		return Invalid
	}
	seen := make(map[int64]bool, len(sources))
	for _, source := range sources {
		if source.Validate() != nil || seen[source.ID] {
			return Invalid
		}
		seen[source.ID] = true
	}
	return nil
}

type ProjectMarkdownLineage struct {
	ProjectMarkdownReceipt
	Sources []WorkNoteRef `json:"sources"`
}

func (v ProjectMarkdownLineage) Validate() error {
	if err := v.ProjectMarkdownReceipt.Validate(); err != nil {
		return err
	}
	return validateProjectMarkdownWorkRefs(v.Sources)
}

func validateProjectMarkdownWorkRefs(sources []WorkNoteRef) error {
	if len(sources) == 0 || len(sources) > MaxProjectMarkdownSources {
		return Invalid
	}
	seen := make(map[int64]bool, len(sources))
	for _, source := range sources {
		if source.Validate() != nil || seen[source.ID] {
			return Invalid
		}
		seen[source.ID] = true
	}
	return nil
}

type ProjectMarkdown struct {
	ProjectMarkdownReceipt
	Content []byte `json:"content"`
}

const ProjectMarkdownPageSize = 32

const MaxProjectMarkdownQueryBytes = 256

type ProjectMarkdownSearch struct {
	Query string `json:"query,omitempty"`
	After string `json:"after,omitempty"`
}

func (v ProjectMarkdownSearch) Validate() error {
	if len(v.Query) > MaxProjectMarkdownQueryBytes || !utf8.ValidString(v.Query) ||
		strings.IndexFunc(v.Query, unicode.IsControl) >= 0 ||
		(v.After != "" && !ValidProjectMarkdownAlias(v.After)) {
		return Invalid
	}
	return nil
}

// NextAfter is the exclusive alias cursor for the next search page.
type ProjectMarkdownIndex struct {
	Entries   []ProjectMarkdownReceipt `json:"entries"`
	NextAfter string                   `json:"next_after,omitempty"`
}

// NextBefore is the exclusive version cursor for the next, older page.
type ProjectMarkdownHistory struct {
	Versions   []ProjectMarkdownReceipt `json:"versions"`
	NextBefore int                      `json:"next_before,omitempty"`
}

func (v ProjectMarkdown) Validate() error {
	if v.ProjectMarkdownReceipt.Validate() != nil || !validProjectMarkdown(v.Content, v.Digest) {
		return Invalid
	}
	return nil
}

func validProjectMarkdown(b []byte, digest string) bool {
	return len(b) > 0 && len(b) <= MaxProjectMarkdownBytes && utf8.Valid(b) && strings.TrimSpace(string(b)) != "" && ValidDigest(digest) && Hash(b) == digest
}
