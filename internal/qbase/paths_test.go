package qbase

import (
	"errors"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestValidateProjectDir(t *testing.T) {
	valid := []struct {
		in  string
		out string
	}{
		{"projects/ledger", "projects/ledger/bean"},
		{"projects/bean", "projects/bean/bean"},
		{"projects/ledger-v2/sub", "projects/ledger-v2/sub/bean"},
	}
	for _, tc := range valid {
		got, err := ValidateProjectDir(tc.in)
		if err != nil {
			t.Fatalf("ValidateProjectDir(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.in {
			t.Fatalf("ValidateProjectDir(%q) = %q", tc.in, got)
		}
		if out := OutputDir(got); out != tc.out {
			t.Fatalf("OutputDir(%q) = %q, want %q", got, out, tc.out)
		}
	}

	denied := []string{
		"",
		".",
		"/",
		"raw",
		"raw/samples",
		"works",
		"works/draft",
		"daily",
		"daily/2026-12-20",
		"inbox",
		"inbox/notes",
		"assets",
		"assets/blobs",
		"assets/blobs/ab",
		".qbase",
		".qbase/data",
		".git",
		".obsidian",
		"wiki",
		"wiki/sub",
		"domains",
		"domains/finance",
		"projects",
		"projects/.hidden",
		"projects/ledger/.hidden",
		"custom/other",
	}
	for _, in := range denied {
		_, err := ValidateProjectDir(in)
		if !errors.Is(err, domain.Denied) {
			t.Fatalf("ValidateProjectDir(%q) err = %v, want domain.Denied", in, err)
		}
	}

	invalid := []string{
		"/projects/ledger",
		"projects/ledger/",
		"projects//ledger",
		"projects/../works",
		"projects/./ledger",
		`projects\ledger`,
		"projects/ledger\x00",
		"projects/ledger\n",
		"projects/-badslug",
	}
	for _, in := range invalid {
		_, err := ValidateProjectDir(in)
		if !errors.Is(err, domain.Invalid) {
			t.Fatalf("ValidateProjectDir(%q) err = %v, want domain.Invalid", in, err)
		}
	}
}

func TestValidateSourceSelectors(t *testing.T) {
	for _, dir := range []string{"raw", "raw/samples", "domains/finance", "wiki", "projects/ledger/specs"} {
		if got, err := ValidateSourceDir(dir); err != nil || got != dir {
			t.Fatalf("ValidateSourceDir(%q) = (%q, %v)", dir, got, err)
		}
	}
	for _, dir := range []string{"works", "works/book", "daily", "inbox", ".qbase", ".git", "assets/blobs", "other"} {
		if _, err := ValidateSourceDir(dir); !errors.Is(err, domain.Denied) {
			t.Fatalf("ValidateSourceDir(%q) err = %v, want domain.Denied", dir, err)
		}
	}

	for _, file := range []string{"raw/samples/a.csv", "domains/finance/rule.md", "wiki/rule.md", "projects/ledger/README.md"} {
		if got, err := ValidateSourcePath(file); err != nil || got != file {
			t.Fatalf("ValidateSourcePath(%q) = (%q, %v)", file, got, err)
		}
	}
	for _, file := range []string{"works/secret.md", "daily/2026-12-20.md", "inbox/todo.md", ".qbase/config.yaml", "assets/blobs/ab/file.png", "README.md", "wiki/.hidden.md"} {
		if _, err := ValidateSourcePath(file); !errors.Is(err, domain.Denied) {
			t.Fatalf("ValidateSourcePath(%q) err = %v, want domain.Denied", file, err)
		}
	}
	for _, file := range []string{"wiki", "raw", "wiki/../works/a.md", "wiki//rule.md", "/wiki/rule.md"} {
		if _, err := ValidateSourcePath(file); !errors.Is(err, domain.Invalid) {
			t.Fatalf("ValidateSourcePath(%q) err = %v, want domain.Invalid", file, err)
		}
	}
}

func TestMarkdownFilenameAndFallback(t *testing.T) {
	if _, err := ValidateMarkdownFilename("delivery_1.md"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, bad := range []string{"", ".hidden.md", "a/b.md", "note.txt", ".md", "../a.md", "-bad.md"} {
		if _, err := ValidateMarkdownFilename(bad); !errors.Is(err, domain.Invalid) {
			t.Fatalf("ValidateMarkdownFilename(%q) err = %v, want domain.Invalid", bad, err)
		}
	}
	digest := domain.Hash([]byte("hello"))
	backup, err := FallbackMarkdownName("delivery_1.md", digest)
	if err != nil {
		t.Fatalf("FallbackMarkdownName error: %v", err)
	}
	want := "delivery_1-bean-" + digest[:8] + ".md"
	if backup != want {
		t.Fatalf("FallbackMarkdownName = %q, want %q", backup, want)
	}

	maxStem := strings.Repeat("a", 128) + ".md"
	if _, err := ValidateMarkdownFilename(maxStem); err != nil {
		t.Fatalf("maxStem should be valid: %v", err)
	}
	longBackup, err := FallbackMarkdownName(maxStem, digest)
	if err != nil {
		t.Fatalf("FallbackMarkdownName(maxStem) error: %v", err)
	}
	if _, err := ValidateMarkdownFilename(longBackup); err != nil {
		t.Fatalf("FallbackMarkdownName result %q failed ValidateMarkdownFilename: %v", longBackup, err)
	}
	wantLongBackup := strings.Repeat("a", 114) + "-bean-" + digest[:8] + ".md"
	if longBackup != wantLongBackup {
		t.Fatalf("FallbackMarkdownName(maxStem) = %q, want %q", longBackup, wantLongBackup)
	}
}

func TestParseConfig(t *testing.T) {
	raw := "\xef\xbb\xbf# qbase config\r\nprotocol: \"qbase/v0\" # comment\r\nname: 'my-vault'\r\n  nested: ignored\r\ncontrol_url: http://evil.invalid\r\n"
	proto, name, err := parseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("parseConfig error: %v", err)
	}
	if proto != ProtocolV0 || name != "my-vault" {
		t.Fatalf("parseConfig = (%q, %q), want (%q, %q)", proto, name, ProtocolV0, "my-vault")
	}

	if _, _, err := parseConfig([]byte("protocol: qbase/v99\n")); !errors.Is(err, domain.Invalid) {
		t.Fatalf("expected invalid for unsupported protocol, got %v", err)
	}
	if _, _, err := parseConfig([]byte("protocol: qbase/v0\x00\n")); !errors.Is(err, domain.Invalid) {
		t.Fatalf("expected invalid for NUL byte, got %v", err)
	}
	if _, _, err := parseConfig([]byte(strings.Repeat("a", MaxConfigBytes+1))); !errors.Is(err, domain.Invalid) {
		t.Fatalf("expected invalid for oversized config, got %v", err)
	}
}
