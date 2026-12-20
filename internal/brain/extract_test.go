package brain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func claudeLine(role, text string) string {
	b, _ := json.Marshal(map[string]any{
		"type": role,
		"message": map[string]any{
			"role": role,
			"content": []map[string]any{
				{"type": "text", "text": text},
			},
		},
	})
	return string(b)
}

func writeTranscript(t *testing.T, dir string, lines ...string) string {
	t.Helper()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func dirtyTestRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "changed.go"), []byte("package changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestParseTranscriptClaudeAndCodex(t *testing.T) {
	lines := []string{
		claudeLine("user", "fix the flaky test"),
		claudeLine("assistant", "I will inspect the test"),
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"codex reply"}]}}`,
		`{"type":"event_msg","payload":{"type":"user_message","message":"codex user"}}`,
		`not json at all`,
		`{"type":"user","message":{"content":[]}}`,
	}
	turns := ParseTranscript([]byte(strings.Join(lines, "\n")))
	if len(turns) != 4 {
		t.Fatalf("parsed %d turns, want 4: %#v", len(turns), turns)
	}
	if turns[0].Role != "user" || turns[0].Text != "fix the flaky test" ||
		turns[1].Role != "assistant" || turns[1].Text != "I will inspect the test" ||
		turns[2].Text != "codex reply" || turns[3].Role != "user" || turns[3].Text != "codex user" {
		t.Fatalf("unexpected turns: %#v", turns)
	}
	if got := ParseTranscript([]byte("random PTY bytes\x1b[31m")); len(got) != 0 {
		t.Fatalf("dirty bytes must not parse as turns: %#v", got)
	}
	formatted := FormatTranscriptTurns(turns, 1024)
	if strings.Index(formatted, "fix the flaky test") > strings.Index(formatted, "codex user") {
		t.Fatalf("format must keep chronological order: %q", formatted)
	}
	// Budget keeps the most recent turns.
	short := FormatTranscriptTurns(turns, len("assistant: codex reply")+5)
	if !strings.Contains(short, "codex") {
		t.Fatalf("truncated transcript should keep recent turns: %q", short)
	}
}

func TestFindTranscriptClaudeAndCodex(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	encoded := encodeClaudeProjectPath(mustAbs(t, repo))
	claudeDir := filepath.Join(home, ".claude", "projects", encoded)
	if err := os.MkdirAll(claudeDir, 0700); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(claudeDir, "old.jsonl")
	newPath := filepath.Join(claudeDir, "new.jsonl")
	_ = os.WriteFile(oldPath, []byte(claudeLine("user", "old")), 0600)
	_ = os.WriteFile(newPath, []byte(claudeLine("user", "new")), 0600)
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(oldPath, past, past)
	if got := FindTranscript("claude", repo, home); got != newPath {
		t.Fatalf("FindTranscript(claude) = %q, want %q", got, newPath)
	}
	if got := FindTranscript("codex", repo, home); got != "" {
		t.Fatalf("FindTranscript(codex) without logs = %q", got)
	}
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "20")
	if err := os.MkdirAll(codexDir, 0700); err != nil {
		t.Fatal(err)
	}
	codexPath := filepath.Join(codexDir, "rollout-test.jsonl")
	_ = os.WriteFile(codexPath, []byte(`{"role":"user","content":"hi"}`), 0600)
	if got := FindTranscript("codex", repo, home); got != codexPath {
		t.Fatalf("FindTranscript(codex) = %q, want %q", got, codexPath)
	}
	if got := FindTranscript("unknown", repo, home); got != "" {
		t.Fatalf("unknown runtime should find nothing, got %q", got)
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestExtractMemoryTriggerGate(t *testing.T) {
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	store := NewStore(filepath.Join(t.TempDir(), "proj"))
	dir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "brain.log")

	// 1. Missing transcript: silent skip, runner never called.
	called := false
	out, err := ExtractMemory(context.Background(), ExtractOptions{
		Store: store, RepoDir: t.TempDir(), Runtime: "claude", TranscriptPath: "",
		HomeDir: t.TempDir(), Now: now, LogPath: logPath,
		Runner: func(context.Context, string, string) ([]byte, error) { called = true; return nil, nil },
	})
	if err != nil || !out.Skipped || called {
		t.Fatalf("missing transcript: out=%+v err=%v called=%v", out, err, called)
	}

	// 2. Non-structured / dirty PTY bytes: no structured turns -> skip.
	dirtyBytes := writeTranscript(t, dir, "just pty noise \x1b[31m", "{broken")
	out, err = ExtractMemory(context.Background(), ExtractOptions{
		Store: store, RepoDir: t.TempDir(), Runtime: "claude", TranscriptPath: dirtyBytes,
		HomeDir: dir, Now: now, LogPath: logPath,
		Runner: func(context.Context, string, string) ([]byte, error) { called = true; return nil, nil },
	})
	if err != nil || !out.Skipped || called {
		t.Fatalf("no structured turns: out=%+v err=%v called=%v", out, err, called)
	}

	// 3. Clean working tree AND fewer than 3 turns -> skip.
	twoTurns := writeTranscript(t, dir, claudeLine("user", "hi"), claudeLine("assistant", "hello"))
	out, err = ExtractMemory(context.Background(), ExtractOptions{
		Store: store, RepoDir: t.TempDir(), Runtime: "claude", TranscriptPath: twoTurns,
		HomeDir: dir, Now: now, LogPath: logPath,
		Runner: func(context.Context, string, string) ([]byte, error) { called = true; return nil, nil },
	})
	if err != nil || !out.Skipped || called || out.SkipReason != "no changes and fewer than 3 turns" {
		t.Fatalf("clean+2 turns should skip: out=%+v err=%v called=%v", out, err, called)
	}

	// 4. Dirty working tree + 2 turns -> triggers; 3 turns clean -> triggers.
	okOutput := []byte(`{"items":[]}`)
	dirty := dirtyTestRepo(t)
	calls := 0
	out, err = ExtractMemory(context.Background(), ExtractOptions{
		Store: store, RepoDir: dirty, Runtime: "claude", TranscriptPath: twoTurns,
		HomeDir: dir, Now: now, LogPath: logPath,
		Runner: func(_ context.Context, runtime, prompt string) ([]byte, error) {
			calls++
			if runtime != "claude" || !strings.Contains(prompt, "hi") {
				t.Errorf("unexpected runner input runtime=%q prompt=%q", runtime, prompt)
			}
			return okOutput, nil
		},
	})
	if err != nil || out.Skipped || calls != 1 {
		t.Fatalf("dirty+2 turns should trigger: out=%+v err=%v calls=%d", out, err, calls)
	}
	threeTurns := writeTranscript(t, dir, claudeLine("user", "one"), claudeLine("assistant", "two"), claudeLine("user", "three"))
	out, err = ExtractMemory(context.Background(), ExtractOptions{
		Store: store, RepoDir: t.TempDir(), Runtime: "claude", TranscriptPath: threeTurns,
		HomeDir: dir, Now: now, LogPath: logPath,
		Runner: func(context.Context, string, string) ([]byte, error) { calls++; return okOutput, nil },
	})
	if err != nil || out.Skipped || calls != 2 {
		t.Fatalf("3 turns should trigger even when clean: out=%+v err=%v calls=%d", out, err, calls)
	}

	// 5. Unsupported runtime skips without calling the extractor.
	out, err = ExtractMemory(context.Background(), ExtractOptions{
		Store: store, RepoDir: dirty, Runtime: "shell", TranscriptPath: threeTurns,
		Now: now, LogPath: logPath,
		Runner: func(context.Context, string, string) ([]byte, error) { calls++; return okOutput, nil },
	})
	if err != nil || !out.Skipped || calls != 2 {
		t.Fatalf("unsupported runtime must skip: out=%+v err=%v calls=%d", out, err, calls)
	}
}

func TestExtractMemoryWhitelistQueueAndSilentNotes(t *testing.T) {
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	store := NewStore(filepath.Join(t.TempDir(), "proj"))
	if err := store.SaveCard(Card{
		ID: "existing-card", Title: "Existing JWT rule", Kind: KindPitfall,
		Branch: "master", Files: []string{"internal/control/auth.go"}, Revision: 1,
		UpdatedAt: now.Add(-24 * time.Hour), Body: "Allow 30s clock skew.",
	}); err != nil {
		t.Fatal(err)
	}
	repo := dirtyTestRepo(t)
	dir := t.TempDir()
	transcript := writeTranscript(t, dir,
		claudeLine("user", "fix jwt clock skew"),
		claudeLine("assistant", "updated jwt verification"),
		claudeLine("user", "run tests"),
	)
	logPath := filepath.Join(t.TempDir(), "logs", "brain.log")

	oversized := strings.Repeat("x", 1600)
	output, _ := json.Marshal(map[string]any{"items": []map[string]any{
		{"action": "merge", "id": "existing-card", "title": "Existing JWT rule", "kind": "pitfall", "body": "Also reject tokens with missing exp."},
		{"action": "create", "id": "new-constraint", "title": "Keep rt in early return", "kind": "constraint", "files": []string{"internal/control/auth.go"}, "body": "Never drop refresh token on skew."},
		{"action": "create", "id": "bad-kind", "title": "Feature work", "kind": "feature", "body": "Should be dropped."},
		{"action": "create", "id": "too-big", "title": "Huge card", "kind": "preference", "body": oversized},
		{"action": "merge", "id": "missing-target", "title": "Ghost", "kind": "pitfall", "body": "No such card."},
		{"action": "note", "id": "impl-summary", "title": "Implemented skew handling", "body": "Refactored JWT checks and added tests."},
	}})
	fenced := append([]byte("```json\n"), output...)
	fenced = append(fenced, []byte("\n```\n")...)

	gotPrompt := ""
	out, err := ExtractMemory(context.Background(), ExtractOptions{
		Store: store, RepoDir: repo, Runtime: "claude", TranscriptPath: transcript,
		HomeDir: dir, Now: now, LogPath: logPath,
		Runner: func(_ context.Context, runtime, prompt string) ([]byte, error) {
			gotPrompt = prompt
			if !strings.Contains(prompt, "- existing-card: Existing JWT rule") {
				t.Errorf("prompt missing existing card titles: %q", prompt)
			}
			if !strings.Contains(prompt, "user: fix jwt clock skew") {
				t.Errorf("prompt missing key turns: %q", prompt)
			}
			return fenced, nil
		},
	})
	if err != nil {
		t.Fatalf("ExtractMemory: %v", err)
	}
	if out.Skipped {
		t.Fatalf("unexpected skip: %+v", out)
	}
	if gotPrompt == "" {
		t.Fatal("runner was not called")
	}
	if len(out.Pending) != 2 {
		t.Fatalf("pending = %d (%+v), want 2", len(out.Pending), out.Pending)
	}
	if out.Pending[0].Action != "merge" || out.Pending[0].ID != "existing-card" ||
		out.Pending[1].Action != "new" || out.Pending[1].ID != "new-constraint" {
		t.Fatalf("unexpected pending items: %+v", out.Pending)
	}
	// Ordinary implementation summary went silently to notes/, not pending.
	if len(out.Notes) != 1 {
		t.Fatalf("notes = %v, want 1 archived note", out.Notes)
	}
	noteData, err := os.ReadFile(out.Notes[0])
	if err != nil || !strings.Contains(string(noteData), "Refactored JWT checks") {
		t.Fatalf("archived note missing content: %q err=%v", noteData, err)
	}
	if !strings.HasPrefix(out.Notes[0], store.NotesDir()) {
		t.Fatalf("note written outside notes dir: %q", out.Notes[0])
	}
	// Nothing pending was committed into brain/ yet.
	cards, err := store.ListCards()
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 || cards[0].Revision != 1 || strings.Contains(cards[0].Body, "missing exp") {
		t.Fatalf("pending must not modify active cards before approval: %+v", cards)
	}
	queue, err := store.LoadPending()
	if err != nil || len(queue) != 2 {
		t.Fatalf("pending queue = %+v err=%v", queue, err)
	}
	if info, err := os.Stat(store.PendingPath()); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatalf("pending queue mode/stat: info=%v err=%v", info, err)
	}
	logData, _ := os.ReadFile(logPath)
	for _, want := range []string{"invalid kind", "1536-byte limit", "missing target"} {
		if !strings.Contains(string(logData), want) {
			t.Fatalf("brain.log missing %q:\n%s", want, logData)
		}
	}

	// Approval: merge bumps revision and combines body; new creates a card.
	merged, err := store.ApprovePending(queue[0], now)
	if err != nil {
		t.Fatalf("approve merge: %v", err)
	}
	if merged.Revision != 2 || !strings.Contains(merged.Body, "Allow 30s clock skew.") ||
		!strings.Contains(merged.Body, "missing exp") {
		t.Fatalf("merged card = %+v", merged)
	}
	created, err := store.ApprovePending(queue[1], now)
	if err != nil {
		t.Fatalf("approve new: %v", err)
	}
	if created.ID != "new-constraint" || created.Revision != 1 || created.Kind != KindConstraint {
		t.Fatalf("created card = %+v", created)
	}
	cards, _ = store.ListCards()
	if len(cards) != 2 {
		t.Fatalf("cards after approvals = %d, want 2", len(cards))
	}
}

func TestExtractMemoryFailureSilentAndLogs(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "proj"))
	dir := t.TempDir()
	transcript := writeTranscript(t, dir,
		claudeLine("user", "one"), claudeLine("assistant", "two"), claudeLine("user", "three"),
	)
	logPath := filepath.Join(t.TempDir(), "brain.log")
	deadline := 50 * time.Millisecond
	out, err := ExtractMemory(context.Background(), ExtractOptions{
		Store: store, RepoDir: dirtyTestRepo(t), Runtime: "codex", TranscriptPath: transcript,
		HomeDir: dir, LogPath: logPath, Timeout: deadline,
		Runner: func(ctx context.Context, runtime, prompt string) ([]byte, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(2 * time.Second):
				return []byte(`{"items":[]}`), nil
			}
		},
	})
	if err != nil {
		t.Fatalf("extraction failure must be silent, got err=%v", err)
	}
	if !out.Skipped || out.SkipReason != "extractor failed" {
		t.Fatalf("expected silent skip, got %+v", out)
	}
	queue, _ := store.LoadPending()
	if len(queue) != 0 {
		t.Fatalf("failure must not queue pending: %+v", queue)
	}
	logData, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(logData), "failed") {
		t.Fatalf("brain.log missing failure record: %q err=%v", logData, err)
	}

	// Invalid JSON output also fails silently.
	out, err = ExtractMemory(context.Background(), ExtractOptions{
		Store: store, RepoDir: dirtyTestRepo(t), Runtime: "codex", TranscriptPath: transcript,
		HomeDir: dir, LogPath: logPath,
		Runner: func(context.Context, string, string) ([]byte, error) { return []byte("not json"), nil },
	})
	if err != nil || !out.Skipped || out.SkipReason != "invalid extraction output" {
		t.Fatalf("invalid output: out=%+v err=%v", out, err)
	}
}

func TestPendingCardEditRoundTripAndQueueDedupe(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "proj"))
	p := PendingCard{
		Action: "merge", ID: "auth-rule", Title: "Auth rule", Kind: KindConstraint,
		Files: []string{"internal/control/auth.go"}, Body: "Keep 30s leeway.",
	}
	raw, err := RenderPendingCard(p)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParsePendingCard(raw)
	if err != nil {
		t.Fatalf("ParsePendingCard: %v\n%s", err, raw)
	}
	if parsed.Action != p.Action || parsed.ID != p.ID || parsed.Title != p.Title || parsed.Kind != p.Kind ||
		len(parsed.Files) != 1 || parsed.Body != p.Body {
		t.Fatalf("pending round-trip mismatch: %+v vs %+v", parsed, p)
	}
	if _, err := store.AppendPending(p, p); err != nil {
		t.Fatalf("AppendPending: %v", err)
	}
	queue, err := store.LoadPending()
	if err != nil || len(queue) != 1 {
		t.Fatalf("duplicate pending should be deduped: %+v err=%v", queue, err)
	}
	if _, err := ParsePendingCard([]byte("---\naction: merge\nid: x\n---\nmissing kind")); !errors.Is(err, ErrInvalidCard) {
		t.Fatalf("invalid pending edit error = %v", err)
	}
}
