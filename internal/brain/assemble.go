package brain

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	// MemoryContractHeader is the fixed declaration prepended to every
	// injected memory fragment. Repository contracts always take precedence.
	MemoryContractHeader = "以下为个人私有项目记忆；若与当前仓库内的 `AGENTS.md` / `CLAUDE.md` 团队公共契约冲突，以仓库内文件为准。"
	// MinInjectCards and MaxInjectCards bound the default injection selection.
	MinInjectCards = 3
	MaxInjectCards = 5
	// StaleAfter is the age after which an unmatched card is demoted.
	StaleAfter = 30 * 24 * time.Hour
)

// RepoContractFiles are read-only repository contract files considered during
// assembly (read only; never modified).
var RepoContractFiles = []string{"AGENTS.md", "CLAUDE.md"}

// AssembleOptions configures context assembly for one task/session.
type AssembleOptions struct {
	Store                *Store
	RepoDir              string
	Runtime              string
	RuntimeVersion       string
	Branch               string
	Query                string
	MaxCards             int
	Now                  time.Time
	SupportsSystemPrompt bool
}

// AssembleResult is the assembled fragment plus the receipt for the drawer.
type AssembleResult struct {
	Fragment string
	Header   string
	Cards    []Card
	Receipt  ContextReceipt
}

type scoredCard struct {
	card  Card
	score int
	stale bool
	bytes []byte
}

// Assemble selects the most relevant non-stale cards, builds the injectable
// fragment, and records a ContextReceipt including repository contract files.
// It is strictly read-only with respect to the business repository.
func Assemble(opts AssembleOptions) (AssembleResult, error) {
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	maxCards := opts.MaxCards
	if maxCards <= 0 {
		maxCards = MaxInjectCards
	}
	slug := ProjectSlug(opts.RepoDir)
	receipt := ContextReceipt{
		SchemaVersion:  ReceiptSchemaVersion,
		ProjectSlug:    slug,
		Runtime:        opts.Runtime,
		RuntimeVersion: opts.RuntimeVersion,
		Sources:        []ContextReceiptSource{},
	}
	result := AssembleResult{Header: MemoryContractHeader, Receipt: receipt}

	var candidates []scoredCard
	if opts.Store != nil {
		cards, err := opts.Store.ListCards()
		if err != nil {
			return result, err
		}
		tokens := queryTokens(opts.Query)
		for _, c := range cards {
			sc := scoreCard(c, opts.RepoDir, opts.Branch, opts.Query, tokens, now)
			if len(sc.bytes) == 0 {
				rendered, err := RenderCard(c)
				if err != nil {
					return result, err
				}
				sc.bytes = rendered
			}
			candidates = append(candidates, sc)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.stale != b.stale {
			return !a.stale
		}
		if a.score != b.score {
			return a.score > b.score
		}
		if !a.card.UpdatedAt.Equal(b.card.UpdatedAt) {
			return a.card.UpdatedAt.After(b.card.UpdatedAt)
		}
		return a.card.ID < b.card.ID
	})
	if len(candidates) > maxCards {
		candidates = candidates[:maxCards]
	}

	var frag bytes.Buffer
	frag.WriteString(MemoryContractHeader)
	frag.WriteString("\n")
	if len(candidates) > 0 {
		fmt.Fprintf(&frag, "\n## Project Brain · %s\n", slug)
	}
	selected := make([]Card, 0, len(candidates))
	for _, sc := range candidates {
		card := sc.card
		card.Stale = sc.stale
		selected = append(selected, card)

		delivery, load := "none", "not_delivered"
		if opts.SupportsSystemPrompt {
			delivery, load = "inline", "delivered"
		}
		receipt.Sources = append(receipt.Sources, ContextReceiptSource{
			Kind:     "brain_card",
			Name:     card.ID,
			Bytes:    len(sc.bytes),
			SHA256:   ShortHash(sc.bytes),
			Delivery: delivery,
			Load:     load,
			Stale:    sc.stale,
		})

		writeCardFragment(&frag, card)
	}

	// Repository contract files are read-only sources listed alongside cards.
	for _, name := range RepoContractFiles {
		full := filepath.Join(opts.RepoDir, name)
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		receipt.Sources = append(receipt.Sources, ContextReceiptSource{
			Kind:     "repo_agents_md",
			Name:     name,
			Bytes:    len(data),
			SHA256:   ShortHash(data),
			Delivery: "file",
			Load:     "verified",
		})
	}

	result.Fragment = frag.String()
	result.Cards = selected
	result.Receipt = receipt
	return result, nil
}

func writeCardFragment(buf *bytes.Buffer, card Card) {
	fmt.Fprintf(buf, "\n### %s\n", card.Title)
	fmt.Fprintf(buf, "- id: %s\n", card.ID)
	fmt.Fprintf(buf, "- kind: %s\n", card.Kind)
	if card.Branch != "" {
		fmt.Fprintf(buf, "- branch: %s\n", card.Branch)
	}
	if len(card.Files) > 0 {
		fmt.Fprintf(buf, "- files: %s\n", strings.Join(card.Files, ", "))
	}
	if card.Stale {
		buf.WriteString("- stale: true\n")
	}
	buf.WriteString("\n")
	buf.WriteString(strings.TrimSpace(card.Body))
	buf.WriteString("\n")
}

func scoreCard(c Card, repoDir, branch, query string, tokens []string, now time.Time) scoredCard {
	sc := scoredCard{card: c}
	existing := 0
	for _, f := range c.Files {
		if _, err := os.Stat(filepath.Join(repoDir, f)); err == nil {
			existing++
		}
	}
	tokenHits := 0
	haystack := strings.ToLower(c.Title + "\n" + c.Body + "\n" + c.ID)
	for _, tok := range tokens {
		if strings.Contains(haystack, tok) {
			tokenHits++
		}
	}
	lowerQuery := strings.ToLower(query)
	for _, f := range c.Files {
		trimmed := strings.TrimSuffix(f, "/")
		if trimmed != "" && strings.Contains(lowerQuery, strings.ToLower(trimmed)) {
			tokenHits += 2
		}
	}
	age := now.Sub(c.UpdatedAt)
	if age < 0 {
		age = 0
	}
	stale := false
	if len(c.Files) > 0 && existing == 0 {
		stale = true
	}
	if age > StaleAfter && tokenHits == 0 {
		stale = true
	}
	sc.stale = stale
	sc.score = tokenHits*2 + existing
	if branch != "" && c.Branch != "" && c.Branch == branch {
		sc.score += 1
	}
	if !stale {
		sc.score += 1
	}
	return sc
}

func queryTokens(query string) []string {
	fields := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	seen := map[string]bool{}
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if len([]rune(f)) < 2 || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}
