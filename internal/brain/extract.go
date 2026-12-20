package brain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	// ExtractionTimeout bounds the low-effort CLI extraction run.
	ExtractionTimeout = 30 * time.Second
	// MaxExtractionPromptBytes bounds the prompt sent to the extractor CLI.
	MaxExtractionPromptBytes = 32 << 10
	// MaxExtractionPending caps pending cards produced by one extraction run.
	MaxExtractionPending = 8
)

// ExtractOptions configures one background memory extraction attempt.
type ExtractOptions struct {
	Store              *Store
	RepoDir            string
	Runtime            string // "claude" | "codex"
	TranscriptPath     string // optional explicit transcript path (tests/hooks)
	HomeDir            string
	Now                time.Time
	Timeout            time.Duration
	MaxTranscriptBytes int
	Runner             func(ctx context.Context, runtime, prompt string) ([]byte, error)
	LogPath            string
}

// ExtractionOutcome reports what a background extraction did. Skipped means no
// CLI call was made or it failed silently; callers must not surface errors.
type ExtractionOutcome struct {
	Skipped    bool
	SkipReason string
	Turns      int
	Dirty      bool
	Pending    []PendingCard
	Notes      []string
	LogPath    string
}

type extractionItem struct {
	Action   string   `json:"action"`
	ID       string   `json:"id"`
	TargetID string   `json:"target_id"`
	Title    string   `json:"title"`
	Kind     string   `json:"kind"`
	Branch   string   `json:"branch"`
	Files    []string `json:"files"`
	Body     string   `json:"body"`
}

type extractionEnvelope struct {
	Items []extractionItem `json:"items"`
}

// ExtractMemory runs the "less is more" background memory extraction:
//   - trigger gate: transcript JSONL must exist and parse; a clean working tree
//     with fewer than 3 turns is skipped;
//   - calls the local CLI at its lowest effort with a 30s timeout;
//   - only pitfall/constraint/preference <=1536B cards become pending items
//     for explicit approval; ordinary summaries go silently to notes/;
//   - all failures are logged to ~/.bean/logs/brain.log and never returned as
//     errors to the interactive session.
func ExtractMemory(parent context.Context, opts ExtractOptions) (ExtractionOutcome, error) {
	if parent == nil {
		parent = context.Background()
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = ExtractionTimeout
	}
	home := opts.HomeDir
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	logPath := opts.LogPath
	if logPath == "" && home != "" {
		logPath = filepath.Join(home, ".bean", "logs", "brain.log")
	}
	outcome := ExtractionOutcome{LogPath: logPath}
	if opts.Store == nil {
		outcome.Skipped, outcome.SkipReason = true, "nil store"
		return outcome, nil
	}
	runtime := strings.ToLower(strings.TrimSpace(opts.Runtime))
	if runtime != "claude" && runtime != "codex" {
		outcome.Skipped, outcome.SkipReason = true, "unsupported runtime"
		return outcome, nil
	}

	transcriptPath := strings.TrimSpace(opts.TranscriptPath)
	if transcriptPath == "" {
		transcriptPath = FindTranscript(runtime, opts.RepoDir, home)
	}
	if transcriptPath == "" {
		outcome.Skipped, outcome.SkipReason = true, "transcript not found"
		return outcome, nil
	}
	data, err := readBoundedFile(transcriptPath, MaxTranscriptBytes)
	if err != nil {
		outcome.Skipped, outcome.SkipReason = true, "transcript unreadable"
		appendBrainLog(logPath, "skip runtime=%s transcript unreadable: %v", runtime, err)
		return outcome, nil
	}
	turns := ParseTranscript(data)
	outcome.Turns = len(turns)
	if len(turns) == 0 {
		outcome.Skipped, outcome.SkipReason = true, "no structured JSONL turns"
		return outcome, nil
	}
	outcome.Dirty = GitDirty(opts.RepoDir)
	// Trigger gate: no working-tree changes AND fewer than 3 turns -> skip.
	if !outcome.Dirty && len(turns) < MinTranscriptTurns {
		outcome.Skipped, outcome.SkipReason = true, "no changes and fewer than 3 turns"
		return outcome, nil
	}

	existingCards, err := opts.Store.ListCards()
	if err != nil {
		outcome.Skipped, outcome.SkipReason = true, "cannot list cards"
		appendBrainLog(logPath, "skip cannot list cards: %v", err)
		return outcome, nil
	}
	maxTranscript := opts.MaxTranscriptBytes
	if maxTranscript <= 0 || maxTranscript > 16<<10 {
		maxTranscript = 12 << 10
	}
	diffStat := GitDiffStat(opts.RepoDir)
	prompt := buildExtractionPrompt(runtime, turns, maxTranscript, diffStat, existingCards)

	runner := opts.Runner
	if runner == nil {
		runner = defaultLowEffortRunner
	}
	runCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	raw, runErr := runner(runCtx, runtime, prompt)
	if runErr != nil {
		outcome.Skipped, outcome.SkipReason = true, "extractor failed"
		appendBrainLog(logPath, "extract runtime=%s failed: %s", runtime, oneLine(runErr.Error()))
		return outcome, nil
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		outcome.Skipped, outcome.SkipReason = true, "extractor returned empty output"
		appendBrainLog(logPath, "extract runtime=%s returned empty output", runtime)
		return outcome, nil
	}
	items, err := parseExtractionOutput(raw)
	if err != nil {
		outcome.Skipped, outcome.SkipReason = true, "invalid extraction output"
		appendBrainLog(logPath, "extract runtime=%s invalid output: %s", runtime, oneLine(err.Error()))
		return outcome, nil
	}

	existingByID := make(map[string]Card, len(existingCards))
	for _, c := range existingCards {
		existingByID[c.ID] = c
	}
	var proposals []PendingCard
	for _, item := range items {
		p, notes, ok := convertExtractionItem(item, existingByID, now, opts.Store, logPath)
		for _, note := range notes {
			outcome.Notes = append(outcome.Notes, note)
		}
		if !ok || p == nil {
			continue
		}
		if len(proposals) >= MaxExtractionPending {
			appendBrainLog(logPath, "drop pending beyond cap=%d id=%s", MaxExtractionPending, p.ID)
			continue
		}
		proposals = append(proposals, *p)
	}
	if len(proposals) > 0 {
		if _, err := opts.Store.AppendPending(proposals...); err != nil {
			outcome.Skipped, outcome.SkipReason = true, "cannot save pending queue"
			appendBrainLog(logPath, "save pending failed: %v", err)
			return outcome, nil
		}
	} else {
		// Still ensure the inbox exists only if something was produced.
		_ = proposals
	}
	outcome.Pending = proposals
	return outcome, nil
}

func convertExtractionItem(item extractionItem, existing map[string]Card, now time.Time, store *Store, logPath string) (*PendingCard, []string, bool) {
	action := strings.ToLower(strings.TrimSpace(item.Action))
	kind := strings.ToLower(strings.TrimSpace(item.Kind))

	// Ordinary implementation summaries are archived silently to notes/ and
	// never raise the pending badge.
	if action == "note" || action == "notes" || kind == "note" || kind == "notes" || kind == "summary" {
		note, path, ok := archiveExtractionNote(item, now, store, logPath)
		_ = note
		if !ok {
			return nil, nil, false
		}
		return nil, []string{path}, true
	}
	if kind != string(KindPitfall) && kind != string(KindConstraint) && kind != string(KindPreference) {
		appendBrainLog(logPath, "drop item invalid kind=%q", kind)
		return nil, nil, false
	}
	switch action {
	case "", "new", "create", "add":
		action = "new"
	case "merge", "update":
		action = "merge"
	default:
		appendBrainLog(logPath, "drop item invalid action=%q", action)
		return nil, nil, false
	}
	id := strings.TrimSpace(item.ID)
	if id == "" {
		id = strings.TrimSpace(item.TargetID)
	}
	if id == "" {
		id = deriveCardID(item.Title)
	}
	if !cardIDPattern.MatchString(id) {
		appendBrainLog(logPath, "drop item invalid id=%q", id)
		return nil, nil, false
	}
	body := strings.TrimSpace(item.Body)
	title := strings.TrimSpace(item.Title)
	if body == "" && title == "" {
		appendBrainLog(logPath, "drop empty item id=%s", id)
		return nil, nil, false
	}
	if title == "" {
		title = id
	}
	if action == "merge" {
		target, ok := existing[id]
		if !ok {
			appendBrainLog(logPath, "drop merge missing target id=%s", id)
			return nil, nil, false
		}
		p := PendingCard{
			Action:    "merge",
			ID:        id,
			Title:     firstNonEmpty(title, target.Title),
			Kind:      CardKind(kind),
			Branch:    firstNonEmpty(strings.TrimSpace(item.Branch), target.Branch),
			Files:     target.Files,
			Body:      body,
			CreatedAt: now,
		}
		if len(item.Files) > 0 {
			p.Files = append([]string(nil), item.Files...)
		}
		// Validate the merged body will fit the 1536-byte limit.
		combined := target.Body
		if body != "" && !strings.Contains(target.Body, body) {
			if strings.TrimSpace(target.Body) == "" {
				combined = body
			} else {
				combined = strings.TrimRight(target.Body, "\n") + "\n\n" + body
			}
		}
		merged := Card{
			ID: id, Title: p.Title, Kind: p.Kind, Branch: p.Branch, Files: p.Files,
			Revision: target.Revision + 1, UpdatedAt: now, Body: combined,
		}
		if _, err := RenderCard(merged); err != nil {
			appendBrainLog(logPath, "drop merge oversized id=%s: %v", id, err)
			return nil, nil, false
		}
		return &p, nil, true
	}
	// New card: prefer merge semantics when the ID already exists.
	if _, exists := existing[id]; exists {
		action = "merge"
		p := PendingCard{Action: "merge", ID: id, Title: title, Kind: CardKind(kind), Branch: strings.TrimSpace(item.Branch), Files: item.Files, Body: body, CreatedAt: now}
		combined := existing[id].Body
		if body != "" && !strings.Contains(existing[id].Body, body) {
			combined = strings.TrimRight(existing[id].Body, "\n") + "\n\n" + body
		}
		merged := Card{ID: id, Title: title, Kind: CardKind(kind), Branch: strings.TrimSpace(item.Branch), Files: item.Files, Revision: existing[id].Revision + 1, UpdatedAt: now, Body: combined}
		if _, err := RenderCard(merged); err != nil {
			appendBrainLog(logPath, "drop merge oversized id=%s: %v", id, err)
			return nil, nil, false
		}
		return &p, nil, true
	}
	p := PendingCard{
		Action:    "new",
		ID:        id,
		Title:     title,
		Kind:      CardKind(kind),
		Branch:    strings.TrimSpace(item.Branch),
		Files:     append([]string(nil), item.Files...),
		Body:      body,
		CreatedAt: now,
	}
	if err := p.Validate(); err != nil {
		appendBrainLog(logPath, "drop invalid pending id=%s: %v", id, err)
		return nil, nil, false
	}
	return &p, nil, true
}

func archiveExtractionNote(item extractionItem, now time.Time, store *Store, logPath string) (string, string, bool) {
	title := strings.TrimSpace(item.Title)
	body := strings.TrimSpace(item.Body)
	if body == "" {
		body = title
		title = ""
	}
	if body == "" {
		appendBrainLog(logPath, "drop empty note item")
		return "", "", false
	}
	seed := strings.TrimSpace(item.ID)
	if seed == "" {
		seed = deriveCardID(title)
	}
	name, err := NoteFilename(seed)
	if err != nil {
		name, _ = NoteFilename("note-" + now.Format("20060102-150405"))
	}
	var content strings.Builder
	if title != "" {
		content.WriteString("# " + title + "\n\n")
	}
	content.WriteString(body)
	if !strings.HasSuffix(content.String(), "\n") {
		content.WriteString("\n")
	}
	path, err := store.AppendNote(name, []byte(content.String()))
	if err != nil {
		appendBrainLog(logPath, "archive note failed: %v", err)
		return "", "", false
	}
	return name, path, true
}

func deriveCardID(title string) string {
	s := strings.ToLower(strings.TrimSpace(title))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 48 {
		out = strings.TrimRight(out[:48], "-")
	}
	if out == "" {
		out = "card"
	}
	if out[0] < 'a' || out[0] > 'z' && (out[0] < '0' || out[0] > '9') {
		out = "card-" + out
	}
	return out
}

func parseExtractionOutput(raw []byte) ([]extractionItem, error) {
	s := strings.TrimSpace(string(raw))
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if idx := strings.LastIndex(s, "```"); idx >= 0 {
			s = s[:idx]
		}
		s = strings.TrimSpace(s)
	}
	if strings.HasPrefix(s, "[") {
		var items []extractionItem
		if err := json.Unmarshal([]byte(s), &items); err == nil {
			return items, nil
		}
	}
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start < 0 || end <= start {
		return nil, errors.New("no JSON object found")
	}
	var env extractionEnvelope
	if err := json.Unmarshal([]byte(s[start:end+1]), &env); err != nil {
		return nil, err
	}
	return env.Items, nil
}

func buildExtractionPrompt(runtime string, turns []TranscriptTurn, maxTranscript int, diffStat string, existing []Card) string {
	var b strings.Builder
	b.WriteString("You extract durable, reusable project memory from one coding-agent session.\n")
	b.WriteString("Return ONLY strict JSON: {\"items\":[ ... ]}. Each item has fields: ")
	b.WriteString("action (\"merge\"|\"create\"|\"note\"), id, title, kind (\"pitfall\"|\"constraint\"|\"preference\"|\"summary\"), files, body.\n")
	b.WriteString("Rules:\n")
	b.WriteString("1. Only durable pitfalls, constraints or preferences are allowed as kinds: pitfall, constraint, preference.\n")
	b.WriteString("2. Each memory body must be <= 1536 bytes. Prefer action=merge with an existing card id when updating an existing memory.\n")
	b.WriteString("3. Ordinary implementation summaries must use action=note (or kind=summary); they are archived silently.\n")
	b.WriteString("4. Never invent secrets, tokens or credentials.\n\n")
	b.WriteString("Existing project memory cards (id: title):\n")
	if len(existing) == 0 {
		b.WriteString("(none)\n")
	}
	for _, c := range existing {
		fmt.Fprintf(&b, "- %s: %s\n", c.ID, oneLine(c.Title))
	}
	b.WriteString("\nGit diff --stat:\n")
	if strings.TrimSpace(diffStat) == "" {
		b.WriteString("(no working tree changes)\n")
	} else {
		b.WriteString(truncateUTF8(diffStat, 4096))
		if !strings.HasSuffix(diffStat, "\n") {
			b.WriteString("\n")
		}
	}
	b.WriteString("\nKey conversation turns (truncated JSONL, runtime=" + runtime + "):\n")
	b.WriteString(FormatTranscriptTurns(turns, maxTranscript))
	b.WriteString("\n")
	if b.Len() > MaxExtractionPromptBytes {
		return truncateUTF8(b.String(), MaxExtractionPromptBytes)
	}
	return b.String()
}

func defaultLowEffortRunner(ctx context.Context, runtime, prompt string) ([]byte, error) {
	var cmd *exec.Cmd
	switch runtime {
	case "claude":
		cmd = exec.CommandContext(ctx, "claude", "-p", "--effort", "low")
	case "codex":
		cmd = exec.CommandContext(ctx, "codex", "exec", "--effort", "low", "-")
	default:
		return nil, fmt.Errorf("unsupported runtime %q", runtime)
	}
	cmd.Stdin = strings.NewReader(prompt)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, errors.New(oneLine(truncateUTF8(msg, 300)))
	}
	return stdout.Bytes(), nil
}

// GitDirty reports whether `git status --porcelain` is non-empty.
func GitDirty(repoDir string) bool {
	if strings.TrimSpace(repoDir) == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", repoDir, "status", "--porcelain").Output()
	if err != nil {
		return false
	}
	return len(bytes.TrimSpace(out)) > 0
}

// GitDiffStat returns a bounded `git diff --stat` summary.
func GitDiffStat(repoDir string) string {
	if strings.TrimSpace(repoDir) == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", repoDir, "diff", "--stat", "HEAD").Output()
	if err != nil {
		out, err = exec.CommandContext(ctx, "git", "-C", repoDir, "diff", "--stat").Output()
	}
	if err != nil {
		return ""
	}
	return truncateUTF8(string(out), 4096)
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func appendBrainLog(logPath, format string, args ...any) {
	if strings.TrimSpace(logPath) == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
		return
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	line := fmt.Sprintf("%s %s\n", time.Now().UTC().Format(time.RFC3339), oneLine(fmt.Sprintf(format, args...)))
	_, _ = f.WriteString(line)
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		s = truncateUTF8(s, 400)
	}
	return s
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
