package domain

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	MaxProjectMarkdownBytes   = 8192
	MaxProjectMarkdownVersion = 2147483647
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

type ProjectMarkdown struct {
	ProjectMarkdownReceipt
	Content []byte `json:"content"`
}

const ProjectMarkdownPageSize = 32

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
