package workerengine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/brain"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/profile"
)

const (
	prefetchSchemaVersion = 1
	MaxTaskBriefBytes     = 8192
)

// PrefetchOptions describes one deterministic task-background bundle.
type PrefetchOptions struct {
	Manifest   domain.WorkflowExecuteManifest
	RepoDir    string
	StateDir   string
	SessionID  string
	BrainStore *brain.Store
	Now        time.Time
}

// BriefTask is the current task portion of a prefetched worker brief.
type BriefTask struct {
	ProjectID    string     `json:"project_id"`
	PlanRevision int        `json:"plan_revision"`
	IssueKey     string     `json:"issue_key"`
	Title        string     `json:"title"`
	Role         string     `json:"role"`
	WritePaths   []string   `json:"write_paths"`
	Checks       [][]string `json:"checks"`
	RunID        string     `json:"run_id"`
	Attempt      int        `json:"attempt"`
	Harness      string     `json:"harness"`
	BaseCommit   string     `json:"base_commit"`
}

// BriefParent carries the parent issue summary when one exists.
type BriefParent struct {
	IssueKey string `json:"issue_key"`
	Summary  string `json:"summary"`
}

// BriefMemory is one selected active memory card.
type BriefMemory struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Kind  string `json:"kind"`
	Body  string `json:"body"`
	Stale bool   `json:"stale,omitempty"`
}

// TaskBrief is the bounded, deterministic worker background bundle. Go
// prepares it once per session; the CLI receives it via environment variables
// instead of being asked to call tools for baseline context.
type TaskBrief struct {
	SchemaVersion int           `json:"schema_version"`
	SessionKey    string        `json:"session_key"`
	Task          BriefTask     `json:"task"`
	Parent        *BriefParent  `json:"parent,omitempty"`
	Constraints   []string      `json:"constraints"`
	Memory        []BriefMemory `json:"memory,omitempty"`
	StaticReused  bool          `json:"static_reused,omitempty"`
	Digest        string        `json:"digest"`
	Text          string        `json:"text"`
}

type prefetchSessionCache struct {
	SchemaVersion int    `json:"schema_version"`
	SessionID     string `json:"session_id"`
	StaticDigest  string `json:"static_digest"`
}

func truncateUTF8(value string, maxBytes int) string {
	value = strings.TrimSpace(value)
	if maxBytes <= 0 || len(value) <= maxBytes {
		return value
	}
	cut := maxBytes
	for cut > 0 && (value[cut]&0xC0) == 0x80 {
		cut--
	}
	return strings.TrimRight(value[:cut], " \t\r\n") + "…"
}

func prefetchSessionID(opts PrefetchOptions) string {
	if strings.TrimSpace(opts.SessionID) != "" {
		return opts.SessionID
	}
	return domain.WorkflowAttachSession(opts.Manifest.RunID, opts.Manifest.Attempt)
}

func prefetchSessionKey(m domain.WorkflowExecuteManifest) string {
	return m.ProjectID + "/" + m.IssueKey + "/" + m.Harness
}

func prefetchCachePath(stateDir, sessionID string) (string, error) {
	if strings.TrimSpace(stateDir) == "" {
		return "", errors.New("prefetch cache requires a worker state directory")
	}
	sum := sha256.Sum256([]byte(sessionID))
	return filepath.Join(stateDir, "prefetch", hex.EncodeToString(sum[:16])+".json"), nil
}

func readPrefetchCache(stateDir, sessionID string) (prefetchSessionCache, bool) {
	path, err := prefetchCachePath(stateDir, sessionID)
	if err != nil {
		return prefetchSessionCache{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 4096 {
		return prefetchSessionCache{}, false
	}
	var cache prefetchSessionCache
	if json.Unmarshal(raw, &cache) != nil || cache.SchemaVersion != prefetchSchemaVersion ||
		cache.SessionID != sessionID || !domain.ValidDigest(cache.StaticDigest) {
		return prefetchSessionCache{}, false
	}
	return cache, true
}

func writePrefetchCache(stateDir, sessionID, staticDigest string) error {
	path, err := prefetchCachePath(stateDir, sessionID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	raw, err := json.Marshal(prefetchSessionCache{
		SchemaVersion: prefetchSchemaVersion, SessionID: sessionID, StaticDigest: staticDigest,
	})
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0600)
}

func readRepoContract(repoDir, name string) string {
	if strings.TrimSpace(repoDir) == "" {
		return ""
	}
	full := filepath.Join(repoDir, name)
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return ""
	}
	raw, err := os.ReadFile(full)
	if err != nil || !utf8.Valid(raw) {
		return ""
	}
	return truncateUTF8(string(raw), 400)
}

func buildConstraints(manifest domain.WorkflowExecuteManifest, repoDir string) []string {
	constraints := make([]string, 0, 5)
	if len(manifest.WritePaths) > 0 {
		constraints = append(constraints, "Write only approved paths: "+strings.Join(manifest.WritePaths, ", "))
	}
	if manifest.ChecksResolved != nil {
		parts := make([]string, 0, len(manifest.ChecksResolved))
		for _, argv := range manifest.ChecksResolved {
			parts = append(parts, strings.Join(argv, " "))
		}
		if len(parts) == 0 {
			constraints = append(constraints, "No extra checks configured")
		} else {
			constraints = append(constraints, "Checks must pass: "+strings.Join(parts, " ; "))
		}
	}
	for _, name := range brain.RepoContractFiles {
		if content := readRepoContract(repoDir, name); content != "" {
			constraints = append(constraints, name+" (read-only, takes precedence over memory): "+content)
		}
	}
	for i := range constraints {
		constraints[i] = truncateUTF8(constraints[i], 400)
	}
	return constraints
}

func buildBriefMemory(store *brain.Store, manifest domain.WorkflowExecuteManifest, repoDir string, now time.Time) ([]BriefMemory, error) {
	if store == nil {
		return nil, nil
	}
	result, err := brain.Assemble(brain.AssembleOptions{
		Store: store, RepoDir: repoDir, Runtime: "worker",
		Query:    manifest.Title + " " + strings.Join(manifest.WritePaths, " "),
		MaxCards: brain.MaxInjectCards, Now: now, SupportsSystemPrompt: true,
	})
	if err != nil {
		return nil, err
	}
	memory := make([]BriefMemory, 0, len(result.Cards))
	for _, card := range result.Cards {
		memory = append(memory, BriefMemory{
			ID: card.ID, Title: card.Title, Kind: string(card.Kind),
			Body: truncateUTF8(card.Body, 512), Stale: card.Stale,
		})
	}
	return memory, nil
}

func renderTaskBriefText(brief TaskBrief) string {
	var b strings.Builder
	b.WriteString("Task: ")
	b.WriteString(brief.Task.Title)
	b.WriteString("\nIssue: ")
	b.WriteString(brief.Task.IssueKey)
	b.WriteString(" | Role: ")
	b.WriteString(brief.Task.Role)
	b.WriteString(" | Run: ")
	b.WriteString(brief.Task.RunID)
	b.WriteString(" attempt ")
	b.WriteString(itoa(brief.Task.Attempt))
	if brief.Task.BaseCommit != "" {
		b.WriteString(" | Base: ")
		b.WriteString(brief.Task.BaseCommit)
	}
	b.WriteByte('\n')
	if brief.Parent != nil {
		b.WriteString("Parent task: ")
		b.WriteString(brief.Parent.IssueKey)
		b.WriteString(" — ")
		b.WriteString(brief.Parent.Summary)
		b.WriteByte('\n')
	}
	if brief.StaticReused {
		b.WriteString("Static project background already supplied in this session.\n")
		return truncateUTF8(b.String(), 2048)
	}
	if len(brief.Constraints) > 0 {
		b.WriteString("Constraints:\n")
		for _, c := range brief.Constraints {
			b.WriteString("- ")
			b.WriteString(c)
			b.WriteByte('\n')
		}
	}
	if len(brief.Memory) > 0 {
		b.WriteString("Project memory:\n")
		for _, m := range brief.Memory {
			b.WriteString("- [")
			b.WriteString(m.Kind)
			b.WriteString("] ")
			b.WriteString(m.Title)
			if m.Stale {
				b.WriteString(" (stale)")
			}
			b.WriteString(": ")
			b.WriteString(m.Body)
			b.WriteByte('\n')
		}
	}
	return truncateUTF8(b.String(), 6144)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [32]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func briefDigest(brief TaskBrief) string {
	copy := brief
	copy.Digest = ""
	raw, _ := json.Marshal(copy)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// PrepareTaskBrief packages the current task, optional parent summary,
// constraints and selected live memory once. When the same session already has
// the same static background, only the dynamic task section is re-emitted.
func PrepareTaskBrief(opts PrefetchOptions) (TaskBrief, error) {
	m := opts.Manifest
	if err := m.ValidateScope(); err != nil {
		return TaskBrief{}, err
	}
	if !domain.ValidProjectID(m.ProjectID) || m.RunID == "" || m.Attempt < 1 {
		return TaskBrief{}, domain.Invalid
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	memory, err := buildBriefMemory(opts.BrainStore, m, opts.RepoDir, now)
	if err != nil {
		return TaskBrief{}, err
	}
	constraints := buildConstraints(m, opts.RepoDir)
	brief := TaskBrief{
		SchemaVersion: prefetchSchemaVersion,
		SessionKey:    prefetchSessionKey(m),
		Task: BriefTask{
			ProjectID: m.ProjectID, PlanRevision: m.PlanRevision, IssueKey: m.IssueKey,
			Title: m.Title, Role: m.Role, WritePaths: append([]string(nil), m.WritePaths...),
			Checks: append([][]string(nil), m.ChecksResolved...), RunID: m.RunID, Attempt: m.Attempt,
			Harness: m.Harness, BaseCommit: m.BaseCommit,
		},
		Constraints: constraints,
		Memory:      memory,
	}
	if m.ParentIssueKey != "" {
		brief.Parent = &BriefParent{IssueKey: m.ParentIssueKey, Summary: m.ParentTitle}
	}
	staticRaw, _ := json.Marshal(struct {
		Constraints []string      `json:"constraints"`
		Memory      []BriefMemory `json:"memory"`
	}{Constraints: brief.Constraints, Memory: brief.Memory})
	staticSum := sha256.Sum256(staticRaw)
	staticDigest := hex.EncodeToString(staticSum[:])

	sessionID := prefetchSessionID(opts)
	if strings.TrimSpace(opts.StateDir) != "" {
		if cache, ok := readPrefetchCache(opts.StateDir, sessionID); ok && cache.StaticDigest == staticDigest &&
			(len(brief.Constraints) > 0 || len(brief.Memory) > 0) {
			brief.StaticReused = true
			brief.Constraints = nil
			brief.Memory = nil
		}
		if !brief.StaticReused {
			if err := writePrefetchCache(opts.StateDir, sessionID, staticDigest); err != nil {
				return TaskBrief{}, err
			}
		}
	}
	brief.Text = renderTaskBriefText(brief)
	// Keep the serialized brief strictly bounded even with escaped JSON.
	for {
		brief.Digest = briefDigest(brief)
		raw, err := json.Marshal(brief)
		if err != nil {
			return TaskBrief{}, err
		}
		if len(raw) <= MaxTaskBriefBytes {
			return brief, nil
		}
		if len(brief.Memory) > 0 {
			brief.Memory = brief.Memory[:len(brief.Memory)-1]
			brief.Text = renderTaskBriefText(brief)
			continue
		}
		if len(brief.Constraints) > 0 {
			brief.Constraints = brief.Constraints[:len(brief.Constraints)-1]
			brief.Text = renderTaskBriefText(brief)
			continue
		}
		return brief, domain.BadArtifact
	}
}

// Env returns bounded process environment entries carrying the brief.
func (b TaskBrief) Env() []string {
	raw, err := json.Marshal(b)
	if err != nil || len(raw) > MaxTaskBriefBytes {
		return nil
	}
	return []string{"BEAN_TASK_BRIEF=" + string(raw), "BEAN_TASK_BRIEF_SHA256=" + b.Digest}
}

// LoadWorkerBrainStore opens the central memory store for a repository when it
// already exists on this worker. It never creates directories or writes files.
func LoadWorkerBrainStore(repoDir string) *brain.Store {
	p, err := profile.Load("")
	if err != nil {
		return nil
	}
	dir, err := brain.StoreDir(p.QBase.VaultDir, repoDir)
	if err != nil {
		return nil
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil
	}
	return brain.NewStore(dir)
}
