package workerengine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/brain"
	"github.com/16deng/bean-agent/internal/domain"
)

func prefetchFixtureManifest() domain.WorkflowExecuteManifest {
	return domain.WorkflowExecuteManifest{
		WorkflowStartReceipt: domain.WorkflowStartReceipt{
			ProjectID: "fixture-project", PlanRevision: 2, PlanDigest: strings.Repeat("d", 64),
			IssueID: "issue_" + strings.Repeat("e", 64), RunID: "run_" + strings.Repeat("f", 64),
			Attempt: 1, Harness: "command", BaseCommit: strings.Repeat("a", 40), Status: "running",
		},
		IssueKey: "develop", ParentIssueKey: "parent", ParentTitle: "Parent summary title",
		Title: "Implement deterministic prefetch", Role: "developer",
		WritePaths: []string{"src/a.go"}, ChecksResolved: domain.WorkflowChecks{{"go", "test", "./src"}},
		UpstreamDeliveries: []domain.WorkflowUpstreamDelivery{},
	}
}

func savePrefetchCard(t *testing.T, store *brain.Store, id, title, body string) {
	t.Helper()
	err := store.SaveCard(brain.Card{
		ID: id, Title: title, Kind: brain.KindPitfall, Revision: 1,
		UpdatedAt: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC), Body: body,
	})
	if err != nil {
		t.Fatalf("SaveCard %s: %v", id, err)
	}
}

func TestPrepareTaskBriefIncludesTaskParentConstraintsAndMemory(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "src", "a.go"), []byte("package src\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("Never modify generated files.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store := brain.NewStore(t.TempDir())
	savePrefetchCard(t, store, "prefetch-card", "Prefetch memory", "Prefer explicit errors in src/a.go.")
	now := time.Date(2026, 12, 23, 9, 30, 0, 0, time.UTC)
	stateDir := t.TempDir()
	brief, err := PrepareTaskBrief(PrefetchOptions{
		Manifest: prefetchFixtureManifest(), RepoDir: repo, StateDir: stateDir,
		SessionID: "pty_session_a", BrainStore: store, Now: now,
	})
	if err != nil {
		t.Fatalf("PrepareTaskBrief: %v", err)
	}
	if brief.SchemaVersion != prefetchSchemaVersion || brief.Task.Title != "Implement deterministic prefetch" ||
		brief.Task.IssueKey != "develop" {
		t.Fatalf("task = %+v", brief.Task)
	}
	if brief.Parent == nil || brief.Parent.IssueKey != "parent" || brief.Parent.Summary != "Parent summary title" {
		t.Fatalf("parent = %+v", brief.Parent)
	}
	joinedConstraints := strings.Join(brief.Constraints, "\n")
	if !strings.Contains(joinedConstraints, "src/a.go") || !strings.Contains(joinedConstraints, "go test ./src") ||
		!strings.Contains(joinedConstraints, "Never modify generated files") {
		t.Fatalf("constraints = %q", joinedConstraints)
	}
	if len(brief.Memory) != 1 || brief.Memory[0].ID != "prefetch-card" ||
		!strings.Contains(brief.Memory[0].Body, "Prefer explicit errors") {
		t.Fatalf("memory = %+v", brief.Memory)
	}
	if !strings.Contains(brief.Text, "Implement deterministic prefetch") ||
		!strings.Contains(brief.Text, "Parent task: parent") ||
		!strings.Contains(brief.Text, "Prefetch memory") {
		t.Fatalf("text = %q", brief.Text)
	}
	if !domain.ValidDigest(brief.Digest) {
		t.Fatalf("digest = %q", brief.Digest)
	}
	env := brief.Env()
	if len(env) != 2 || !strings.HasPrefix(env[0], "BEAN_TASK_BRIEF=") || env[1] != "BEAN_TASK_BRIEF_SHA256="+brief.Digest {
		t.Fatalf("env = %#v", env)
	}
	var decoded TaskBrief
	if err := json.Unmarshal([]byte(strings.TrimPrefix(env[0], "BEAN_TASK_BRIEF=")), &decoded); err != nil ||
		decoded.Digest != brief.Digest || decoded.Task.RunID != brief.Task.RunID {
		t.Fatalf("env JSON roundtrip = %+v err=%v", decoded, err)
	}
	// Business repository stays read-only (no brief/cache files written there).
	entries, err := os.ReadDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("business repo gained files: %v", entries)
	}
}

func TestPrepareTaskBriefSkipsStaticBackgroundOnSameSession(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("Stay read-only.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store := brain.NewStore(t.TempDir())
	savePrefetchCard(t, store, "session-card", "Session memory", "Do not repeat static background.")
	stateDir := t.TempDir()
	opts := PrefetchOptions{
		Manifest: prefetchFixtureManifest(), RepoDir: repo, StateDir: stateDir,
		SessionID: "pty_session_same", BrainStore: store,
		Now: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC),
	}
	first, err := PrepareTaskBrief(opts)
	if err != nil {
		t.Fatal(err)
	}
	if first.StaticReused || len(first.Memory) == 0 || len(first.Constraints) == 0 || !strings.Contains(first.Text, "Session memory") {
		t.Fatalf("first brief = %+v", first)
	}
	second, err := PrepareTaskBrief(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !second.StaticReused || len(second.Memory) != 0 || len(second.Constraints) != 0 ||
		strings.Contains(second.Text, "Session memory") || strings.Contains(second.Text, "Stay read-only") ||
		!strings.Contains(second.Text, "Implement deterministic prefetch") {
		t.Fatalf("second brief = %+v", second)
	}
	if second.Digest == first.Digest {
		t.Fatal("dynamic brief digest should differ after static omission")
	}
	other, err := PrepareTaskBrief(func() PrefetchOptions {
		next := opts
		next.SessionID = "pty_session_other"
		return next
	}())
	if err != nil {
		t.Fatal(err)
	}
	if other.StaticReused || len(other.Memory) == 0 || len(other.Constraints) == 0 {
		t.Fatalf("new session brief = %+v", other)
	}
	// A changed static background is injected again within the same session.
	savePrefetchCard(t, store, "session-card-2", "Second memory", "New constraint lens.")
	changed, err := PrepareTaskBrief(opts)
	if err != nil {
		t.Fatal(err)
	}
	if changed.StaticReused || len(changed.Memory) == 0 || !strings.Contains(changed.Text, "Second memory") {
		t.Fatalf("changed static brief = %+v", changed)
	}
}

func TestPrepareTaskBriefIsBounded(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte(strings.Repeat("<constraint>", 500)), 0600); err != nil {
		t.Fatal(err)
	}
	store := brain.NewStore(t.TempDir())
	for _, id := range []string{"card-a", "card-b", "card-c", "card-d", "card-e", "card-f"} {
		savePrefetchCard(t, store, id, "Title "+id, strings.Repeat("body ", 200))
	}
	manifest := prefetchFixtureManifest()
	manifest.Title = strings.Repeat("T", 300)
	manifest.WritePaths = []string{"src/a.go"}
	brief, err := PrepareTaskBrief(PrefetchOptions{
		Manifest: manifest, RepoDir: repo, StateDir: t.TempDir(),
		SessionID: "pty_bounded", BrainStore: store,
		Now: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("PrepareTaskBrief bounded: %v", err)
	}
	raw, err := json.Marshal(brief)
	if err != nil || len(raw) > MaxTaskBriefBytes {
		t.Fatalf("brief JSON = %d bytes err=%v (max %d)", len(raw), err, MaxTaskBriefBytes)
	}
	if len(brief.Env()) != 2 || !strings.Contains(brief.Text, "Task:") {
		t.Fatalf("env/text missing: env=%d text=%q", len(brief.Env()), brief.Text)
	}
}

func TestPrepareTaskBriefRejectsInvalidManifest(t *testing.T) {
	manifest := prefetchFixtureManifest()
	manifest.ParentTitle = ""
	if _, err := PrepareTaskBrief(PrefetchOptions{Manifest: manifest, RepoDir: t.TempDir()}); err == nil {
		t.Fatal("manifest with parent key but empty parent title accepted")
	}
}
