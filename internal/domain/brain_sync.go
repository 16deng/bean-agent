package domain

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxBrainSyncPayloadBytes bounds one synchronized snapshot payload.
	MaxBrainSyncPayloadBytes = 64 << 10
	// MaxBrainCards mirrors the active card cap enforced by internal/brain.
	MaxBrainCards = 15
	// MaxBrainCardBytes mirrors the per-card rendered cap in internal/brain.
	MaxBrainCardBytes  = 1536
	MaxBrainTitleBytes = 200
	MaxBrainCardFiles  = 32
	MaxBrainSlugBytes  = 128
)

var (
	brainCardIDPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	brainSyncSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,127}$`)
)

// BrainCard is the wire form of one active central memory card.
type BrainCard struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Kind      string    `json:"kind"`
	Branch    string    `json:"branch,omitempty"`
	Files     []string  `json:"files,omitempty"`
	Revision  int       `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
	Body      string    `json:"body"`
}

// Validate bounds one synchronized card. Heading/frontmatter overhead is
// re-checked by internal/brain against its rendered card limit before writes.
func (c BrainCard) Validate() error {
	if !brainCardIDPattern.MatchString(c.ID) {
		return Invalid
	}
	switch c.Kind {
	case "pitfall", "constraint", "preference":
	default:
		return Invalid
	}
	if strings.TrimSpace(c.Title) == "" || len(c.Title) > MaxBrainTitleBytes || !utf8.ValidString(c.Title) ||
		strings.ContainsAny(c.Title, "\r\n\x00") {
		return Invalid
	}
	if strings.TrimSpace(c.Branch) != "" {
		if len(c.Branch) > MaxBrainSlugBytes || !utf8.ValidString(c.Branch) ||
			strings.ContainsFunc(c.Branch, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return Invalid
		}
	}
	if len(c.Files) > MaxBrainCardFiles {
		return Invalid
	}
	for _, f := range c.Files {
		if !validBrainCardFile(f) {
			return Invalid
		}
	}
	if c.Revision < 1 || c.UpdatedAt.IsZero() {
		return Invalid
	}
	if strings.TrimSpace(c.Body) == "" || len(c.Body) > MaxBrainCardBytes || !utf8.ValidString(c.Body) ||
		strings.IndexByte(c.Body, 0) >= 0 {
		return Invalid
	}
	return nil
}

func validBrainCardFile(f string) bool {
	if f == "" || len(f) > 256 || strings.ContainsRune(f, '\\') || strings.HasPrefix(f, "/") ||
		strings.HasPrefix(f, ".") || !utf8.ValidString(f) ||
		strings.IndexFunc(f, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return false
	}
	for _, part := range strings.Split(strings.TrimSuffix(f, "/"), "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// BrainSnapshot is the bounded, deterministic payload stored in bean_v2_brain.
type BrainSnapshot struct {
	SchemaVersion int         `json:"schema_version"`
	Cards         []BrainCard `json:"cards"`
}

// Validate enforces the schema version, card cap, unique IDs and payload cap.
func (s BrainSnapshot) Validate() error {
	if s.SchemaVersion != 1 || s.Cards == nil || len(s.Cards) > MaxBrainCards {
		return Invalid
	}
	seen := make(map[string]bool, len(s.Cards))
	for _, card := range s.Cards {
		if card.Validate() != nil || seen[card.ID] {
			return Invalid
		}
		seen[card.ID] = true
	}
	raw, err := json.Marshal(s)
	if err != nil || len(raw) > MaxBrainSyncPayloadBytes {
		return Invalid
	}
	return nil
}

// ValidBrainSyncSlug reports whether a project_slug is safe to store.
func ValidBrainSyncSlug(slug string) bool {
	return slug == "" || (len(slug) <= MaxBrainSlugBytes && brainSyncSlugPattern.MatchString(slug) && !strings.Contains(slug, ".."))
}

// BrainSyncWrite is the strict PUT request body for a brain snapshot.
type BrainSyncWrite struct {
	ProjectSlug string        `json:"project_slug,omitempty"`
	Payload     BrainSnapshot `json:"payload"`
}

// Validate checks the optional slug and the bounded snapshot.
func (w BrainSyncWrite) Validate() error {
	if !ValidBrainSyncSlug(w.ProjectSlug) || w.Payload.Validate() != nil {
		return Invalid
	}
	return nil
}

// BrainSyncView is the owner-visible stored brain snapshot and revision.
type BrainSyncView struct {
	ProjectID   string        `json:"project_id"`
	ProjectSlug string        `json:"project_slug"`
	Revision    int           `json:"revision"`
	UpdatedAt   time.Time     `json:"updated_at"`
	Payload     BrainSnapshot `json:"payload"`
}

// Validate checks a stored snapshot against one project and revision bounds.
func (v BrainSyncView) Validate(projectID string) error {
	if !ValidProjectID(projectID) || v.ProjectID != projectID || !ValidBrainSyncSlug(v.ProjectSlug) ||
		v.Revision < 1 || v.Revision > math.MaxInt32 || v.UpdatedAt.IsZero() || v.Payload.Validate() != nil {
		return Invalid
	}
	return nil
}

// BrainSyncConflict reports an optimistic-lock mismatch and carries the
// current remote snapshot so the caller can reconcile without losing data.
type BrainSyncConflict struct {
	Current BrainSyncView
}

func (e *BrainSyncConflict) Error() string { return string(Stale) }

// Is matches domain.Stale for callers that only distinguish stale revisions.
func (e *BrainSyncConflict) Is(target error) bool { return target == Stale }

// DecodeBrainSnapshot parses a strict snapshot payload (no unknown fields).
func DecodeBrainSnapshot(raw []byte) (BrainSnapshot, error) {
	var snapshot BrainSnapshot
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snapshot); err != nil {
		return BrainSnapshot{}, fmt.Errorf("%w: %v", Invalid, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return BrainSnapshot{}, Invalid
	}
	if err := snapshot.Validate(); err != nil {
		return BrainSnapshot{}, err
	}
	return snapshot, nil
}
