package brain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// PendingCard is a memory card proposed by background extraction and awaiting
// explicit user approval in the review drawer.
type PendingCard struct {
	Action    string    `json:"action"` // "merge" (update existing card) | "new"
	ID        string    `json:"id"`     // target card ID for merge, new ID for new
	Title     string    `json:"title"`
	Kind      CardKind  `json:"kind"`
	Branch    string    `json:"branch,omitempty"`
	Files     []string  `json:"files,omitempty"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at,omitempty"`
}

// ActionLabel returns the human-readable Chinese review label.
func (p PendingCard) ActionLabel() string {
	if p.Action == "merge" {
		return "更新旧卡"
	}
	return "新增"
}

// Validate checks a pending card's persisted fields and 1536-byte limit.
func (p PendingCard) Validate() error {
	action := strings.ToLower(strings.TrimSpace(p.Action))
	if action != "merge" && action != "new" {
		return fmt.Errorf("%w: pending action %q", ErrInvalidCard, p.Action)
	}
	rev := 1
	if action == "merge" {
		rev = 2
	}
	card := Card{
		ID:        p.ID,
		Title:     p.Title,
		Kind:      p.Kind,
		Branch:    p.Branch,
		Files:     append([]string(nil), p.Files...),
		Revision:  rev,
		UpdatedAt: time.Now().UTC(),
		Body:      p.Body,
	}
	if err := card.Validate(); err != nil {
		return err
	}
	if _, err := RenderCard(card); err != nil {
		return err
	}
	return nil
}

// RenderPendingCard renders a pending card as an editable Markdown document.
func RenderPendingCard(p PendingCard) ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString("---\n")
	fmt.Fprintf(&b, "action: %s\n", strings.ToLower(strings.TrimSpace(p.Action)))
	fmt.Fprintf(&b, "id: %s\n", p.ID)
	fmt.Fprintf(&b, "title: %s\n", p.Title)
	fmt.Fprintf(&b, "kind: %s\n", p.Kind)
	if strings.TrimSpace(p.Branch) != "" {
		fmt.Fprintf(&b, "branch: %s\n", p.Branch)
	}
	if len(p.Files) > 0 {
		b.WriteString("files:\n")
		for _, f := range p.Files {
			fmt.Fprintf(&b, "  - %s\n", f)
		}
	}
	b.WriteString("---\n")
	b.WriteString(strings.TrimLeft(p.Body, "\n"))
	if !strings.HasSuffix(b.String(), "\n") {
		b.WriteByte('\n')
	}
	return b.Bytes(), nil
}

// ParsePendingCard parses an edited pending card document.
func ParsePendingCard(data []byte) (PendingCard, error) {
	if !utf8Valid(data) {
		return PendingCard{}, fmt.Errorf("%w: pending file not UTF-8", ErrInvalidCard)
	}
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return PendingCard{}, fmt.Errorf("%w: missing pending frontmatter", ErrInvalidCard)
	}
	rest := s[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return PendingCard{}, fmt.Errorf("%w: unterminated pending frontmatter", ErrInvalidCard)
	}
	head := rest[:end]
	body := rest[end+len("\n---"):]
	body = strings.TrimPrefix(body, "\n")
	body = strings.TrimRight(body, "\n")
	var p PendingCard
	inFiles := false
	for _, rawLine := range strings.Split(head, "\n") {
		line := strings.TrimRight(rawLine, " \t")
		if line == "" {
			continue
		}
		if inFiles && strings.HasPrefix(strings.TrimSpace(line), "- ") {
			p.Files = append(p.Files, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- ")))
			continue
		}
		inFiles = false
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			return PendingCard{}, fmt.Errorf("%w: malformed pending line %q", ErrInvalidCard, line)
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		switch key {
		case "action":
			p.Action = strings.ToLower(val)
		case "id":
			p.ID = val
		case "title":
			p.Title = val
		case "kind":
			p.Kind = CardKind(val)
		case "branch":
			p.Branch = val
		case "files":
			if val == "" {
				inFiles = true
			}
		}
	}
	p.Body = body
	if err := p.Validate(); err != nil {
		return PendingCard{}, err
	}
	return p, nil
}

// InboxDir returns <project>/inbox for pending review items.
func (s *Store) InboxDir() string {
	if s == nil {
		return ""
	}
	return filepath.Join(s.dir, "inbox")
}

// PendingPath returns <project>/inbox/pending.json.
func (s *Store) PendingPath() string {
	if s == nil {
		return ""
	}
	return filepath.Join(s.InboxDir(), "pending.json")
}

// LoadPending loads the pending review queue (missing file yields empty queue).
func (s *Store) LoadPending() ([]PendingCard, error) {
	if s == nil {
		return nil, nil
	}
	data, err := os.ReadFile(s.PendingPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	var items []PendingCard
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, fmt.Errorf("parse pending queue: %w", err)
	}
	return items, nil
}

// SavePending atomically persists the pending review queue as 0600 JSON.
func (s *Store) SavePending(items []PendingCard) error {
	if s == nil {
		return errors.New("brain: nil store")
	}
	if err := os.MkdirAll(s.InboxDir(), 0700); err != nil {
		return err
	}
	if items == nil {
		items = []PendingCard{}
	}
	data, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return atomicWriteFile(s.PendingPath(), data, 0600)
}

// AppendPending appends new pending cards, skipping exact duplicates.
func (s *Store) AppendPending(items ...PendingCard) ([]PendingCard, error) {
	if s == nil {
		return nil, errors.New("brain: nil store")
	}
	queue, err := s.LoadPending()
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if err := item.Validate(); err != nil {
			return nil, err
		}
		dup := false
		for _, existing := range queue {
			if existing.Action == item.Action && existing.ID == item.ID && existing.Body == item.Body &&
				existing.Title == item.Title && existing.Kind == item.Kind {
				dup = true
				break
			}
		}
		if !dup {
			queue = append(queue, item)
		}
	}
	if err := s.SavePending(queue); err != nil {
		return nil, err
	}
	return queue, nil
}

// GetCard loads a single active card by ID.
func (s *Store) GetCard(id string) (Card, bool, error) {
	if s == nil || !cardIDPattern.MatchString(id) {
		return Card{}, false, nil
	}
	data, err := os.ReadFile(filepath.Join(s.BrainDir(), id+".md"))
	if errors.Is(err, os.ErrNotExist) {
		return Card{}, false, nil
	}
	if err != nil {
		return Card{}, false, err
	}
	card, err := ParseCard(data)
	if err != nil {
		return Card{}, false, err
	}
	return card, true, nil
}

// ApprovePending commits one pending card into brain/: "new" creates a card,
// "merge" appends the new body to the existing card and bumps its revision.
func (s *Store) ApprovePending(p PendingCard, now time.Time) (Card, error) {
	if s == nil {
		return Card{}, errors.New("brain: nil store")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	action := strings.ToLower(strings.TrimSpace(p.Action))
	switch action {
	case "new":
		card := Card{
			ID:        p.ID,
			Title:     p.Title,
			Kind:      p.Kind,
			Branch:    p.Branch,
			Files:     append([]string(nil), p.Files...),
			Revision:  1,
			UpdatedAt: now,
			Body:      p.Body,
		}
		if err := s.SaveCard(card); err != nil {
			return Card{}, err
		}
		return card, nil

	case "merge":
		existing, ok, err := s.GetCard(p.ID)
		if err != nil {
			return Card{}, err
		}
		if !ok {
			return Card{}, fmt.Errorf("%w: merge target %q not found", ErrInvalidCard, p.ID)
		}
		merged := existing
		if strings.TrimSpace(p.Title) != "" {
			merged.Title = p.Title
		}
		if p.Kind != "" {
			merged.Kind = p.Kind
		}
		if strings.TrimSpace(p.Branch) != "" {
			merged.Branch = p.Branch
		}
		if len(p.Files) > 0 {
			merged.Files = append([]string(nil), p.Files...)
		}
		addition := strings.TrimSpace(p.Body)
		if addition != "" && !strings.Contains(existing.Body, addition) {
			if strings.TrimSpace(existing.Body) == "" {
				merged.Body = addition
			} else {
				merged.Body = strings.TrimRight(existing.Body, "\n") + "\n\n" + addition
			}
		}
		merged.Revision = existing.Revision + 1
		merged.UpdatedAt = now
		if err := s.SaveCard(merged); err != nil {
			return Card{}, err
		}
		return merged, nil

	default:
		return Card{}, fmt.Errorf("%w: pending action %q", ErrInvalidCard, p.Action)
	}
}

func utf8Valid(data []byte) bool {
	return len(data) > 0 && bytes.IndexByte(data, 0) < 0 && utf8.Valid(data)
}
