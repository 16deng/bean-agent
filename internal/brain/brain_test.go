package brain

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSlugFromRemoteAndProjectFallback(t *testing.T) {
	cases := map[string]string{
		"git@github.com:16deng/bean-agent.git":       "github.com-16deng-bean-agent",
		"https://github.com/16deng/bean-agent.git":   "github.com-16deng-bean-agent",
		"https://user@github.com/16deng/bean-agent":  "github.com-16deng-bean-agent",
		"ssh://git@github.com/16deng/bean-agent.git": "github.com-16deng-bean-agent",
		"": "",
	}
	for remote, want := range cases {
		if got := slugFromRemote(remote); got != want {
			t.Errorf("slugFromRemote(%q) = %q, want %q", remote, got, want)
		}
	}

	dir := filepath.Join(t.TempDir(), "My Project")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	slug := ProjectSlug(dir)
	if !strings.HasPrefix(slug, "local-my-project-") {
		t.Fatalf("fallback slug = %q, want local-my-project-<sha8>", slug)
	}
	if len(slug) != len("local-my-project-")+8 {
		t.Fatalf("fallback slug suffix length = %d, slug=%q", len(slug), slug)
	}
	if again := ProjectSlug(dir); again != slug {
		t.Fatalf("slug not deterministic: %q vs %q", slug, again)
	}

	if _, err := exec.LookPath("git"); err == nil {
		repo := t.TempDir()
		runGit(t, repo, "init", "-q")
		runGit(t, repo, "remote", "add", "origin", "git@github.com:16deng/bean-agent.git")
		if got := ProjectSlug(repo); got != "github.com-16deng-bean-agent" {
			t.Fatalf("git remote slug = %q", got)
		}
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestCardRoundTripAndSave(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "proj"))
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	card := Card{
		ID:        "auth-jwt-clock-skew",
		Title:     "JWT 校验必须允许 30s 时钟偏移",
		Kind:      KindPitfall,
		Branch:    "master",
		Files:     []string{"internal/control/auth.go"},
		Revision:  2,
		UpdatedAt: now,
		Body:      "测试机与主机构建容器存在约 15 秒时钟差，必须保留 30s leeway。",
	}
	if err := store.SaveCard(card); err != nil {
		t.Fatalf("SaveCard: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(store.BrainDir(), card.ID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "kind: pitfall") || !strings.Contains(string(raw), "revision: 2") {
		t.Fatalf("unexpected rendered card:\n%s", raw)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(store.BrainDir(), card.ID+".md"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("card file mode = %o, want 0600", info.Mode().Perm())
		}
	}
	cards, err := store.ListCards()
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 {
		t.Fatalf("ListCards len = %d", len(cards))
	}
	got := cards[0]
	if got.ID != card.ID || got.Title != card.Title || got.Kind != card.Kind || got.Branch != card.Branch ||
		got.Revision != card.Revision || !got.UpdatedAt.Equal(card.UpdatedAt) || len(got.Files) != 1 ||
		got.Files[0] != card.Files[0] || got.Body != card.Body {
		t.Fatalf("round-trip mismatch:\n got=%+v\nwant=%+v", got, card)
	}
}

func TestCardHateLimits(t *testing.T) {
	store := NewStore(t.TempDir())
	big := Card{
		ID:        "too-large",
		Title:     "Oversized",
		Kind:      KindConstraint,
		UpdatedAt: time.Now().UTC(),
		Body:      strings.Repeat("x", MaxCardBytes),
	}
	if _, err := RenderCard(big); !errors.Is(err, ErrCardTooLarge) {
		t.Fatalf("RenderCard oversized error = %v, want ErrCardTooLarge", err)
	}
	if err := store.SaveCard(big); !errors.Is(err, ErrCardTooLarge) {
		t.Fatalf("SaveCard oversized error = %v, want ErrCardTooLarge", err)
	}
	if _, err := os.Stat(filepath.Join(store.BrainDir(), big.ID+".md")); !os.IsNotExist(err) {
		t.Fatalf("oversized card must not be written, stat err=%v", err)
	}

	now := time.Now().UTC()
	for i := 0; i < MaxCards; i++ {
		id := "card-" + string(rune('a'+i))
		if err := store.SaveCard(Card{
			ID: id, Title: "Card " + id, Kind: KindPreference, UpdatedAt: now, Body: "short body",
		}); err != nil {
			t.Fatalf("SaveCard #%d: %v", i, err)
		}
	}
	err := store.SaveCard(Card{ID: "card-extra", Title: "Extra", Kind: KindPitfall, UpdatedAt: now, Body: "short"})
	if !errors.Is(err, ErrTooManyCards) {
		t.Fatalf("16th card error = %v, want ErrTooManyCards", err)
	}
	// Updating an existing card is still allowed at capacity.
	if err := store.SaveCard(Card{ID: "card-a", Title: "Updated", Kind: KindPitfall, UpdatedAt: now, Body: "changed"}); err != nil {
		t.Fatalf("update existing card at capacity: %v", err)
	}
	if err := store.SaveCard(Card{ID: "bad id", Title: "x", Kind: KindPitfall, Body: "b"}); !errors.Is(err, ErrInvalidCard) {
		t.Fatalf("invalid id error = %v", err)
	}
	if err := store.SaveCard(Card{ID: "bad-kind", Title: "x", Kind: CardKind("note"), Body: "b"}); !errors.Is(err, ErrInvalidCard) {
		t.Fatalf("invalid kind error = %v", err)
	}
}

func TestAssembleStaleDemotionAndZeroRepoWrites(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "internal", "mux"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "internal", "mux", "detect.go"), []byte("package mux\n"), 0600); err != nil {
		t.Fatal(err)
	}
	agents := []byte("# Team contract\nUse Go.\n")
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), agents, 0600); err != nil {
		t.Fatal(err)
	}
	before := snapshotDir(t, repo)

	store := NewStore(filepath.Join(t.TempDir(), "brain-proj"))
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	cards := []Card{
		{
			ID: "detect-debounce", Title: "Detect working to idle requires 3 samples", Kind: KindConstraint,
			Branch: "master", Files: []string{"internal/mux/detect.go"}, UpdatedAt: now.Add(-time.Hour),
			Body: "Use 3 consecutive idle samples with 700ms cap.",
		},
		{
			ID: "missing-file", Title: "Deleted path card", Kind: KindPitfall,
			Branch: "master", Files: []string{"internal/mux/deleted.go"}, UpdatedAt: now.Add(-time.Hour),
			Body: "This card points at a file that no longer exists.",
		},
		{
			ID: "ancient-unmatched", Title: "Old unrelated note", Kind: KindPreference,
			Branch: "other", Files: []string{"internal/mux/detect.go"}, UpdatedAt: now.Add(-45 * 24 * time.Hour),
			Body: "Nothing about the current query.",
		},
	}
	for _, c := range cards {
		if err := store.SaveCard(c); err != nil {
			t.Fatalf("SaveCard %s: %v", c.ID, err)
		}
	}

	res, err := Assemble(AssembleOptions{
		Store:                store,
		RepoDir:              repo,
		Runtime:              "claude",
		RuntimeVersion:       "2.1.x",
		Branch:               "master",
		Query:                "fix detect debounce subtle bug",
		MaxCards:             3,
		Now:                  now,
		SupportsSystemPrompt: true,
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if !strings.HasPrefix(res.Fragment, MemoryContractHeader) {
		t.Fatalf("fragment missing fixed header: %q", res.Fragment)
	}
	if len(res.Cards) != 3 {
		t.Fatalf("selected %d cards, want 3", len(res.Cards))
	}
	if res.Cards[0].ID != "detect-debounce" || res.Cards[0].Stale {
		t.Fatalf("top card = %+v, want non-stale detect-debounce", res.Cards[0])
	}
	if res.Cards[len(res.Cards)-1].Stale != true {
		t.Fatalf("stale cards must be demoted to the end: %+v", res.Cards)
	}
	if res.Receipt.SchemaVersion != 1 || res.Receipt.Runtime != "claude" || res.Receipt.ProjectSlug == "" {
		t.Fatalf("unexpected receipt header: %+v", res.Receipt)
	}
	var cardSources, repoSources int
	for _, src := range res.Receipt.Sources {
		if len(src.SHA256) != 12 {
			t.Fatalf("sha256 short hash %q is not 12 chars", src.SHA256)
		}
		switch src.Kind {
		case "brain_card":
			cardSources++
			if src.Delivery != "inline" || src.Load != "delivered" {
				t.Fatalf("supported runtime should deliver inline: %+v", src)
			}
			if !src.Stale && src.Name == "missing-file" {
				t.Fatalf("missing-file must be marked stale in receipt")
			}
		case "repo_agents_md":
			repoSources++
			if src.Name != "AGENTS.md" || src.Delivery != "file" || src.Load != "verified" || src.Bytes != len(agents) {
				t.Fatalf("unexpected repo source: %+v", src)
			}
			if src.SHA256 != ShortHash(agents) {
				t.Fatalf("repo source hash mismatch")
			}
		}
	}
	if cardSources != 3 || repoSources != 1 {
		t.Fatalf("receipt sources card=%d repo=%d", cardSources, repoSources)
	}

	raw, err := res.Receipt.MarshalIndent()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("consecutive idle samples")) || bytes.Contains(raw, []byte("Team contract")) {
		t.Fatalf("receipt must not contain memory/contract bodies: %s", raw)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("receipt JSON invalid: %v", err)
	}

	after := snapshotDir(t, repo)
	if before != after {
		t.Fatalf("Assemble modified repository:\nbefore=%s\nafter=%s", before, after)
	}
}

func TestAssembleUnsupportedSystemPromptAndRepoContractReadOnly(t *testing.T) {
	repo := t.TempDir()
	claudeMD := []byte("# CLAUDE.md\nRepo rules.\n")
	if err := os.WriteFile(filepath.Join(repo, "CLAUDE.md"), claudeMD, 0600); err != nil {
		t.Fatal(err)
	}
	store := NewStore(t.TempDir())
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	if err := store.SaveCard(Card{
		ID: "zero-repo-writes", Title: "Never write into repo", Kind: KindConstraint,
		Files: []string{"cmd/bean/"}, UpdatedAt: now, Body: "Only pass memory via CLI flags.",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := Assemble(AssembleOptions{
		Store: store, RepoDir: repo, Runtime: "codex", Query: "zero repo writes",
		Now: now, SupportsSystemPrompt: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Fragment, "Team") {
		t.Fatalf("unexpected fragment content: %q", res.Fragment)
	}
	var sawCard, sawRepo bool
	for _, src := range res.Receipt.Sources {
		switch src.Kind {
		case "brain_card":
			sawCard = true
			if src.Delivery != "none" || src.Load != "not_delivered" {
				t.Fatalf("unsupported runtime must record not_delivered: %+v", src)
			}
		case "repo_agents_md":
			sawRepo = true
			if src.Name != "CLAUDE.md" || src.Bytes != len(claudeMD) || src.SHA256 != ShortHash(claudeMD) {
				t.Fatalf("unexpected CLAUDE.md source: %+v", src)
			}
		}
	}
	if !sawCard || !sawRepo {
		t.Fatalf("receipt missing expected sources: %+v", res.Receipt.Sources)
	}
	got, err := os.ReadFile(filepath.Join(repo, "CLAUDE.md"))
	if err != nil || !bytes.Equal(got, claudeMD) {
		t.Fatalf("CLAUDE.md was modified: %q err=%v", got, err)
	}
	entries, err := os.ReadDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "CLAUDE.md" {
		t.Fatalf("repo gained files: %+v", entries)
	}
}

func TestAppendNoteZeroOverwrite(t *testing.T) {
	store := NewStore(t.TempDir())
	first, err := store.AppendNote("task-2026-12-20", []byte("# Task\n\nSummary one\n"))
	if err != nil {
		t.Fatalf("AppendNote: %v", err)
	}
	same, err := store.AppendNote("task-2026-12-20.md", []byte("# Task\n\nSummary one\n"))
	if err != nil || same != first {
		t.Fatalf("identical note should be idempotent: path=%q err=%v first=%q", same, err, first)
	}
	different, err := store.AppendNote("task-2026-12-20", []byte("# Task\n\nSummary two\n"))
	if err != nil {
		t.Fatalf("conflicting AppendNote: %v", err)
	}
	if different == first {
		t.Fatalf("differing note must not overwrite %q", first)
	}
	if !strings.HasPrefix(filepath.Base(different), "task-2026-12-20-bean-") {
		t.Fatalf("fallback note name = %q", different)
	}
	orig, _ := os.ReadFile(first)
	if string(orig) != "# Task\n\nSummary one\n" {
		t.Fatalf("original note changed: %q", orig)
	}
	if _, err := store.AppendNote("../escape", []byte("x")); err == nil {
		t.Fatal("invalid note name must be rejected")
	}
}

func snapshotDir(t *testing.T, root string) string {
	t.Helper()
	var sb strings.Builder
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		sb.WriteString(rel + "|" + info.Mode().String() + "|")
		if !d.IsDir() {
			data, rerr := os.ReadFile(p)
			if rerr != nil {
				return rerr
			}
			sb.WriteString(ShortHash(data))
		}
		sb.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sb.String()
}
