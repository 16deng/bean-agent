// Package brain implements the central per-project memory store: active
// Markdown memory cards under brain/*.md (hard 1536-byte / 15-card limits),
// archived notes under notes/*.md, context assembly, and injection receipts.
//
// The package never writes into the business repository it reads from; all
// writes stay inside the central brain directory.
package brain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/qbase"
)

const (
	CardDir      = "brain"
	NotesDir     = "notes"
	MaxCardBytes = 1536
	MaxCards     = 15
	MaxNoteBytes = 64 * 1024
)

var (
	ErrCardTooLarge = errors.New("brain: card exceeds 1536-byte limit")
	ErrTooManyCards = errors.New("brain: project already has 15 active cards")
	ErrInvalidCard  = errors.New("brain: invalid card")
	ErrFileConflict = errors.New("brain: note file conflict")
)

// CardKind classifies an active memory card.
type CardKind string

const (
	KindPitfall    CardKind = "pitfall"
	KindConstraint CardKind = "constraint"
	KindPreference CardKind = "preference"
)

// Card is one active project memory entry stored at brain/<id>.md.
type Card struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Kind      CardKind  `json:"kind"`
	Branch    string    `json:"branch,omitempty"`
	Files     []string  `json:"files,omitempty"`
	Revision  int       `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
	Body      string    `json:"body"`

	// Stale is computed during assembly; it is not persisted.
	Stale bool `json:"stale,omitempty"`
}

var cardIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Validate checks a card's persisted fields (not its size).
func (c Card) Validate() error {
	if !cardIDPattern.MatchString(c.ID) {
		return fmt.Errorf("%w: id %q", ErrInvalidCard, c.ID)
	}
	switch c.Kind {
	case KindPitfall, KindConstraint, KindPreference:
	default:
		return fmt.Errorf("%w: kind %q", ErrInvalidCard, c.Kind)
	}
	if strings.TrimSpace(c.Title) == "" || len(c.Title) > 200 || strings.ContainsAny(c.Title, "\r\n") {
		return fmt.Errorf("%w: title", ErrInvalidCard)
	}
	if strings.TrimSpace(c.Body) == "" || !utf8.ValidString(c.Body) || strings.IndexByte(c.Body, 0) >= 0 {
		return fmt.Errorf("%w: body", ErrInvalidCard)
	}
	if c.Revision < 0 {
		return fmt.Errorf("%w: revision", ErrInvalidCard)
	}
	if len(c.Files) > 32 {
		return fmt.Errorf("%w: too many files", ErrInvalidCard)
	}
	for _, f := range c.Files {
		if !validCardFile(f) {
			return fmt.Errorf("%w: file path %q", ErrInvalidCard, f)
		}
	}
	return nil
}

func validCardFile(f string) bool {
	if f == "" || len(f) > 256 || strings.ContainsRune(f, '\\') || strings.HasPrefix(f, "/") || strings.HasPrefix(f, ".") {
		return false
	}
	if !utf8.ValidString(f) || strings.IndexFunc(f, func(r rune) bool { return r < 0x20 }) >= 0 {
		return false
	}
	for _, part := range strings.Split(strings.TrimSuffix(f, "/"), "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// RenderCard serializes a card to its Markdown + YAML frontmatter form.
func RenderCard(c Card) ([]byte, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	rev := c.Revision
	if rev == 0 {
		rev = 1
	}
	updated := c.UpdatedAt
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	var b bytes.Buffer
	b.WriteString("---\n")
	fmt.Fprintf(&b, "id: %s\n", c.ID)
	fmt.Fprintf(&b, "title: %s\n", c.Title)
	fmt.Fprintf(&b, "kind: %s\n", c.Kind)
	if strings.TrimSpace(c.Branch) != "" {
		fmt.Fprintf(&b, "branch: %s\n", c.Branch)
	}
	if len(c.Files) > 0 {
		b.WriteString("files:\n")
		for _, f := range c.Files {
			fmt.Fprintf(&b, "  - %s\n", f)
		}
	}
	fmt.Fprintf(&b, "revision: %d\n", rev)
	fmt.Fprintf(&b, "updated_at: %s\n", updated.UTC().Format(time.RFC3339))
	b.WriteString("---\n")
	b.WriteString(strings.TrimLeft(c.Body, "\n"))
	if !strings.HasSuffix(b.String(), "\n") {
		b.WriteByte('\n')
	}
	if b.Len() > MaxCardBytes {
		return nil, ErrCardTooLarge
	}
	return b.Bytes(), nil
}

// ParseCard parses a card Markdown file.
func ParseCard(data []byte) (Card, error) {
	if len(data) > MaxCardBytes {
		return Card{}, ErrCardTooLarge
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return Card{}, ErrInvalidCard
	}
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return Card{}, fmt.Errorf("%w: missing frontmatter", ErrInvalidCard)
	}
	rest := s[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return Card{}, fmt.Errorf("%w: unterminated frontmatter", ErrInvalidCard)
	}
	head := rest[:end]
	body := rest[end+len("\n---"):]
	body = strings.TrimPrefix(body, "\n")
	body = strings.TrimRight(body, "\n")

	var c Card
	inFiles := false
	for _, rawLine := range strings.Split(head, "\n") {
		line := strings.TrimRight(rawLine, " \t")
		if line == "" {
			continue
		}
		if inFiles && strings.HasPrefix(strings.TrimSpace(line), "- ") {
			c.Files = append(c.Files, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- ")))
			continue
		}
		inFiles = false
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			return Card{}, fmt.Errorf("%w: malformed frontmatter line %q", ErrInvalidCard, line)
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		switch key {
		case "id":
			c.ID = val
		case "title":
			c.Title = val
		case "kind":
			c.Kind = CardKind(val)
		case "branch":
			c.Branch = val
		case "files":
			if val == "" {
				inFiles = true
			} else if val == "[]" {
				c.Files = nil
			} else {
				c.Files = append(c.Files, strings.Trim(val, "[]"))
			}
		case "revision":
			n, err := strconv.Atoi(val)
			if err != nil {
				return Card{}, fmt.Errorf("%w: revision", ErrInvalidCard)
			}
			c.Revision = n
		case "updated_at":
			t, err := time.Parse(time.RFC3339, val)
			if err != nil {
				return Card{}, fmt.Errorf("%w: updated_at", ErrInvalidCard)
			}
			c.UpdatedAt = t
		}
	}
	if c.Revision == 0 {
		c.Revision = 1
	}
	c.Body = body
	if err := c.Validate(); err != nil {
		return Card{}, err
	}
	return c, nil
}

// Store is a per-project central brain directory containing brain/ and notes/.
type Store struct {
	dir string
}

// NewStore opens a project brain directory layout rooted at projectDir.
func NewStore(projectDir string) *Store {
	return &Store{dir: projectDir}
}

// ProjectDir returns the project memory root.
func (s *Store) ProjectDir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

// BrainDir returns <project>/brain.
func (s *Store) BrainDir() string {
	if s == nil {
		return ""
	}
	return filepath.Join(s.dir, CardDir)
}

// NotesDir returns <project>/notes.
func (s *Store) NotesDir() string {
	if s == nil {
		return ""
	}
	return filepath.Join(s.dir, NotesDir)
}

// ListCards loads all active cards from brain/*.md.
func (s *Store) ListCards() ([]Card, error) {
	if s == nil {
		return nil, nil
	}
	entries, err := os.ReadDir(s.BrainDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cards := make([]Card, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.BrainDir(), entry.Name()))
		if err != nil {
			return nil, err
		}
		card, err := ParseCard(data)
		if err != nil {
			return nil, fmt.Errorf("brain card %s: %w", entry.Name(), err)
		}
		if entry.Name() != card.ID+".md" {
			return nil, fmt.Errorf("brain card %s: id mismatch %w", entry.Name(), ErrInvalidCard)
		}
		cards = append(cards, card)
	}
	sort.Slice(cards, func(i, j int) bool {
		if !cards[i].UpdatedAt.Equal(cards[j].UpdatedAt) {
			return cards[i].UpdatedAt.After(cards[j].UpdatedAt)
		}
		return cards[i].ID < cards[j].ID
	})
	return cards, nil
}

// SaveCard atomically writes a card to brain/<id>.md, enforcing the 1536-byte
// per-card and 15-card per-project hard limits.
func (s *Store) SaveCard(c Card) error {
	if s == nil {
		return errors.New("brain: nil store")
	}
	if c.Revision == 0 {
		c.Revision = 1
	}
	rendered, err := RenderCard(c)
	if err != nil {
		return err
	}
	if len(rendered) > MaxCardBytes {
		return ErrCardTooLarge
	}
	target := filepath.Join(s.BrainDir(), c.ID+".md")
	if _, statErr := os.Stat(target); errors.Is(statErr, os.ErrNotExist) {
		cards, err := s.ListCards()
		if err != nil {
			return err
		}
		if len(cards) >= MaxCards {
			return ErrTooManyCards
		}
	} else if statErr != nil {
		return statErr
	}
	if err := os.MkdirAll(s.BrainDir(), 0700); err != nil {
		return err
	}
	return atomicWriteFile(target, rendered, 0600)
}

// DeleteCard removes an active card.
func (s *Store) DeleteCard(id string) error {
	if !cardIDPattern.MatchString(id) {
		return fmt.Errorf("%w: id %q", ErrInvalidCard, id)
	}
	err := os.Remove(filepath.Join(s.BrainDir(), id+".md"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// AppendNote writes a historical note under notes/<name>.md using zero-overwrite
// semantics (reuses qbase filename validation and fallback naming).
func (s *Store) AppendNote(name string, content []byte) (string, error) {
	if s == nil {
		return "", errors.New("brain: nil store")
	}
	if !strings.HasSuffix(name, ".md") {
		name += ".md"
	}
	name, err := qbase.ValidateMarkdownFilename(name)
	if err != nil {
		return "", err
	}
	if len(content) == 0 || len(content) > MaxNoteBytes || !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return "", fmt.Errorf("%w: note content", ErrInvalidCard)
	}
	if err := os.MkdirAll(s.NotesDir(), 0700); err != nil {
		return "", err
	}
	digest := sha256.Sum256(content)
	hexDigest := hex.EncodeToString(digest[:])
	writeExclusive := func(filename string) (string, bool, error) {
		full := filepath.Join(s.NotesDir(), filename)
		f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err == nil {
			if _, werr := f.Write(content); werr != nil {
				_ = f.Close()
				_ = os.Remove(full)
				return "", false, werr
			}
			if cerr := f.Close(); cerr != nil {
				return "", false, cerr
			}
			return full, true, nil
		}
		if errors.Is(err, os.ErrExist) {
			existing, rerr := os.ReadFile(full)
			if rerr == nil && bytes.Equal(existing, content) {
				return full, false, nil
			}
			return "", false, os.ErrExist
		}
		return "", false, err
	}
	full, _, err := writeExclusive(name)
	if err == nil {
		return full, nil
	}
	if !errors.Is(err, os.ErrExist) {
		return "", err
	}
	fallback, ferr := qbase.FallbackMarkdownName(name, hexDigest)
	if ferr != nil {
		return "", err
	}
	if got, _, secondErr := writeExclusive(fallback); secondErr == nil {
		return got, nil
	}
	return "", ErrFileConflict
}

func atomicWriteFile(target string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, ".brain-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	committed = true
	return os.Chmod(target, mode)
}

// ProjectSlug returns the canonical project identifier for a repository.
// Git repositories with an origin remote map to a normalized remote slug
// (for example github.com-16deng-bean-agent); otherwise the fallback is
// local-<basename>-<sha8(absPath)>.
func ProjectSlug(repoDir string) string {
	if remote := gitOriginRemote(repoDir); remote != "" {
		if slug := slugFromRemote(remote); slug != "" {
			return slug
		}
	}
	abs, err := filepath.Abs(repoDir)
	if err != nil {
		abs = repoDir
	}
	base := sanitizeSegment(filepath.Base(filepath.Clean(abs)))
	if base == "" {
		base = "project"
	}
	sum := sha256.Sum256([]byte(filepath.ToSlash(filepath.Clean(abs))))
	return "local-" + base + "-" + hex.EncodeToString(sum[:])[:8]
}

// StoreDir returns the project brain directory: ~/.bean/brain/<slug> by default,
// or <vault>/<slug>/bean when a qbase vault directory is configured.
func StoreDir(vaultDir, repoDir string) (string, error) {
	slug := ProjectSlug(repoDir)
	if strings.TrimSpace(vaultDir) == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".bean", "brain", slug), nil
	}
	vault := strings.TrimSpace(vaultDir)
	if strings.HasPrefix(vault, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		vault = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(vault, "~"), string(os.PathSeparator)))
	}
	return filepath.Join(vault, slug, qbase.BeanSubdir), nil
}

func gitOriginRemote(repoDir string) string {
	cmd := exec.Command("git", "-C", repoDir, "remote", "get-url", "origin")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func slugFromRemote(remote string) string {
	s := strings.TrimSpace(remote)
	if s == "" {
		return ""
	}
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+3:]
	}
	s = strings.TrimSuffix(s, "/")
	if cut := firstIndexAny(s, "/:"); cut >= 0 {
		host := s[:cut]
		rest := s[cut+1:]
		if at := strings.LastIndex(host, "@"); at >= 0 {
			host = host[at+1:]
		}
		rest = strings.TrimSuffix(strings.Trim(rest, "/"), ".git")
		if host == "" || rest == "" {
			return ""
		}
		return sanitizeSegment(host + "-" + rest)
	}
	return ""
}

func firstIndexAny(s, chars string) int {
	idx := -1
	for _, c := range chars {
		if i := strings.IndexRune(s, c); i >= 0 && (idx < 0 || i < idx) {
			idx = i
		}
	}
	return idx
}

func sanitizeSegment(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-'
		if ok {
			b.WriteRune(r)
			lastDash = r == '-'
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-.")
	if len(out) > 96 {
		out = strings.TrimRight(out[:96], "-.")
	}
	return out
}

// NoteFilename sanitizes a note id into a valid Markdown filename.
func NoteFilename(id string) (string, error) {
	s := sanitizeSegment(id)
	if s == "" {
		return "", fmt.Errorf("%w: note name", ErrInvalidCard)
	}
	if !strings.HasSuffix(s, ".md") {
		s += ".md"
	}
	return qbase.ValidateMarkdownFilename(s)
}
