// Package qbase implements local qbase/v0 directory-role boundaries and
// exclusive Markdown publication without depending on an external qbase binary.
package qbase

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

const (
	ProtocolV0            = "qbase/v0"
	ProtocolPlain         = "plain"
	BeanSubdir            = "bean"
	MaxConfigBytes        = 64 * 1024
	MaxInspectSourceBytes = 16 * 1024 * 1024

	ErrFileConflict domain.Fault = "file_conflict"
)

var (
	allowedSourceRoots = map[string]bool{
		"raw":      true,
		"domains":  true,
		"wiki":     true,
		"projects": true,
	}
	forbiddenOutputRoots = map[string]bool{
		"raw":       true,
		"works":     true,
		"daily":     true,
		"inbox":     true,
		"assets":    true,
		"wiki":      true,
		"domains":   true,
		".qbase":    true,
		".git":      true,
		".obsidian": true,
	}
	projectSlugPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	markdownFilePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.md$`)
)

// Inspection describes a read-only boundary check on a vault.
type Inspection struct {
	VaultIdentity string            `json:"vault_identity"`
	Protocol      string            `json:"protocol"`
	VaultName     string            `json:"vault_name,omitempty"`
	ProjectDir    string            `json:"project_dir"`
	OutputDir     string            `json:"output_dir"`
	OutputExists  bool              `json:"output_exists"`
	SourceDir     string            `json:"source_dir,omitempty"`
	Source        *SourceInspection `json:"source,omitempty"`
}

// SourceInspection reports metadata for a verified read-only source file.
type SourceInspection struct {
	RelPath         string `json:"rel_path"`
	SizeBytes       int    `json:"size_bytes"`
	SHA256          string `json:"sha256"`
	ValidUTF8       bool   `json:"valid_utf8"`
	WithinNoteLimit bool   `json:"within_note_limit"`
}

// PublishReceipt records an exclusive Markdown write inside a vault output directory.
type PublishReceipt struct {
	RelPath  string `json:"rel_path"`
	SHA256   string `json:"sha256"`
	State    string `json:"state"`
	Fallback bool   `json:"fallback,omitempty"`
}

// NormalizeRelPath validates a canonical POSIX relative path with no traversal,
// empty segments, backslashes, control characters, or hidden segments.
func NormalizeRelPath(rel string) (string, error) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") || strings.ContainsRune(rel, '\\') {
		return "", fmt.Errorf("invalid relative path %q: %w", rel, domain.Invalid)
	}
	if !utf8.ValidString(rel) || strings.IndexFunc(rel, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("invalid characters in relative path %q: %w", rel, domain.Invalid)
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("non-canonical segment in relative path %q: %w", rel, domain.Invalid)
		}
		if strings.HasPrefix(part, ".") {
			return "", fmt.Errorf("hidden path segment %q is not allowed: %w", part, domain.Denied)
		}
	}
	return rel, nil
}

// ValidateProjectDir checks that rel selects a project directory under projects/<slug>.
func ValidateProjectDir(rel string) (string, error) {
	if rel == "" || rel == "." || rel == "/" {
		return "", fmt.Errorf("vault root cannot be an output project directory: %w", domain.Denied)
	}
	if strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") || strings.ContainsRune(rel, '\\') {
		return "", fmt.Errorf("invalid project directory %q: %w", rel, domain.Invalid)
	}
	if !utf8.ValidString(rel) || strings.IndexFunc(rel, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("invalid characters in project directory %q: %w", rel, domain.Invalid)
	}
	parts := strings.Split(rel, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("non-canonical segment in project directory %q: %w", rel, domain.Invalid)
		}
	}
	if forbiddenOutputRoots[parts[0]] || strings.HasPrefix(parts[0], ".") {
		return "", fmt.Errorf("output directory %q enters forbidden root %q: %w", rel, parts[0], domain.Denied)
	}
	if parts[0] != "projects" {
		return "", fmt.Errorf("output project directory %q must be under projects/: %w", rel, domain.Denied)
	}
	if len(parts) < 2 {
		return "", fmt.Errorf("output project directory %q must specify a project under projects/: %w", rel, domain.Denied)
	}
	for _, part := range parts[1:] {
		if strings.HasPrefix(part, ".") {
			return "", fmt.Errorf("hidden segment %q is not allowed in output path: %w", part, domain.Denied)
		}
	}
	if !projectSlugPattern.MatchString(parts[1]) {
		return "", fmt.Errorf("invalid project directory slug %q: %w", parts[1], domain.Invalid)
	}
	return rel, nil
}

// OutputDir returns the canonical bean output directory inside a validated project directory.
func OutputDir(projectDir string) string {
	return path.Join(projectDir, BeanSubdir)
}

// ValidateSourceDir checks that rel points to an allowed read-only source directory.
func ValidateSourceDir(rel string) (string, error) {
	norm, err := NormalizeRelPath(rel)
	if err != nil {
		return "", err
	}
	root := strings.Split(norm, "/")[0]
	if !allowedSourceRoots[root] {
		return "", fmt.Errorf("source directory %q is outside allowed roots (raw, domains, wiki, projects): %w", rel, domain.Denied)
	}
	return norm, nil
}

// ValidateSourcePath checks that rel selects a file inside an allowed read-only source root.
func ValidateSourcePath(rel string) (string, error) {
	norm, err := NormalizeRelPath(rel)
	if err != nil {
		return "", err
	}
	parts := strings.Split(norm, "/")
	if !allowedSourceRoots[parts[0]] {
		return "", fmt.Errorf("source path %q is outside allowed roots (raw, domains, wiki, projects): %w", rel, domain.Denied)
	}
	if len(parts) < 2 {
		return "", fmt.Errorf("source path %q must select a file inside %s/: %w", rel, parts[0], domain.Invalid)
	}
	return norm, nil
}

// ValidateOutputSubdir checks a relative subdirectory beneath <project_dir>/bean.
func ValidateOutputSubdir(subdir string) (string, error) {
	return NormalizeRelPath(subdir)
}

// ValidateMarkdownFilename checks a single-segment .md filename for exclusive output.
func ValidateMarkdownFilename(name string) (string, error) {
	if !markdownFilePattern.MatchString(name) {
		return "", fmt.Errorf("invalid markdown filename %q: %w", name, domain.Invalid)
	}
	return name, nil
}

// FallbackMarkdownName builds the deterministic conflict-preserving backup filename.
// The result always satisfies ValidateMarkdownFilename.
func FallbackMarkdownName(name, digest string) (string, error) {
	if _, err := ValidateMarkdownFilename(name); err != nil {
		return "", err
	}
	if !domain.ValidDigest(digest) {
		return "", domain.Invalid
	}
	const maxFallbackStem = 114 // 114 + len("-bean-") + 8 == 128
	stem := strings.TrimSuffix(name, ".md")
	if len(stem) > maxFallbackStem {
		stem = stem[:maxFallbackStem]
	}
	return stem + "-bean-" + digest[:8] + ".md", nil
}

func pathsOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func pathWithin(target, dir string) bool {
	return target == dir || strings.HasPrefix(target, dir+"/")
}

func withinNoteLimit(content []byte) bool {
	return len(content) > 0 &&
		len(content) <= domain.MaxProjectMarkdownBytes &&
		utf8.Valid(content) &&
		bytes.IndexByte(content, 0) < 0 &&
		strings.TrimSpace(string(content)) != ""
}

// parseConfig inspects harmless protocol/name metadata in .qbase/config.yaml.
// It never reads credentials or remote addresses from local vault files.
func parseConfig(data []byte) (protocol string, vaultName string, err error) {
	if len(data) > MaxConfigBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", "", fmt.Errorf("invalid .qbase/config.yaml: %w", domain.Invalid)
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	protocol = ProtocolV0
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Only inspect top-level keys (unindented).
		if line[0] == ' ' || line[0] == '\t' {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = stripYAMLInlineValue(val)
		switch key {
		case "protocol":
			if val != "" {
				if val != ProtocolV0 {
					return "", "", fmt.Errorf("unsupported qbase protocol %q: %w", val, domain.Invalid)
				}
				protocol = val
			}
		case "name", "vault_name":
			if vaultName == "" && val != "" && len(val) <= 128 && strings.IndexFunc(val, unicode.IsControl) < 0 {
				vaultName = val
			}
		}
	}
	return protocol, vaultName, nil
}

func stripYAMLInlineValue(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') {
		q := s[0]
		if end := strings.IndexByte(s[1:], q); end >= 0 {
			return s[1 : 1+end]
		}
	}
	if idx := strings.Index(s, " #"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}
