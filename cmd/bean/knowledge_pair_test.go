//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/live"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"github.com/jackc/pgx/v5"
)

func pairCLI(t *testing.T, ctx context.Context, f *fixture, token string, args ...string) *exec.Cmd {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.CommandContext(ctx, bin, args...)
	c.Dir = f.root
	c.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token}
	return c
}

func savePairNote(t *testing.T, f *fixture, alias string, previous int, body string) domain.ProjectMarkdownReceipt {
	t.Helper()
	c := pairCLI(t, t.Context(), f, f.owner, "knowledge", "save", alias, strconv.Itoa(previous))
	c.Stdin = strings.NewReader(body)
	out, err := c.CombinedOutput()
	var got domain.ProjectMarkdownReceipt
	want := domain.ProjectMarkdownReceipt{Alias: alias, Version: previous + 1, Digest: domain.Hash([]byte(body))}
	if err != nil || json.Unmarshal(out, &got) != nil || got != want {
		t.Fatalf("save %s version %d: %s %v", alias, previous+1, out, err)
	}
	return got
}

func pairDraftArgs(budget int, choices ...domain.KnowledgeChoice) []string {
	args := []string{"draft-code", "main", "--knowledge-pair", strconv.Itoa(budget)}
	for _, c := range choices {
		args = append(args, c.Alias, strconv.Itoa(c.Version), c.Digest, c.Reason)
	}
	return args
}

func TestProjectKnowledgePairCLI(t *testing.T) {
	f := codingProject(t)
	titles := [2]string{"# Month boundary\r\n", "# 审计规则\n"}
	summaries := [2]string{"Include the first day.\r\n", "保留分币精度。\n"}
	budget := len(summaries[0]) + len(summaries[1])
	var choices []domain.KnowledgeChoice
	want := domain.KnowledgeManifest{BudgetBytes: budget}
	for i, alias := range []string{"calendar", "audit"} {
		body := titles[i] + "\n" + summaries[i] + "\nFull text details are out of this test's byte budget.\n"
		receipt := savePairNote(t, f, alias, 0, body)
		choice := domain.KnowledgeChoice{ProjectMarkdownReceipt: receipt, Reason: "Verify rule for " + alias}
		choices = append(choices, choice)
		want.Entries = append(want.Entries, domain.KnowledgeEntry{KnowledgeChoice: choice, TitleHash: domain.Hash([]byte(titles[i])), SummaryHash: domain.Hash([]byte(summaries[i]))})
	}
	private := savePairNote(t, f, "unselected", 0, "Private material with unrelated content.\n")
	args := pairDraftArgs(budget, choices...)
	f.call(f.main, "scope_denied", args...)
	draft := f.call(f.owner, "", args...)
	hash := draft["sha256"].(string)
	tampered := want
	tampered.BudgetBytes++
	wrongScope := domain.CodingSpec("main")
	wrongScope.ManifestHash = tampered.Digest()
	f.call(f.owner, "stale_revision", "approve", "1", wrongScope.Digest())
	tampered = domain.KnowledgeManifest{BudgetBytes: budget, Entries: append([]domain.KnowledgeEntry(nil), want.Entries...)}
	tampered.Entries[0].Reason = "a different purpose"
	wrongScope.ManifestHash = tampered.Digest()
	f.call(f.owner, "stale_revision", "approve", "1", wrongScope.Digest())
	f.call(f.main, "plan_not_approved", "delegate", "1", hash)
	f.call(f.main, "scope_denied", "approve", "1", hash)
	f.call(f.owner, "", "approve", "1", hash)
	newer := savePairNote(t, f, "calendar", 1, "# Different edition\n\nThis newer rule was never approved.\n")
	savePairNote(t, f, "audit", 1, "# Different audit\n\nAnother rule for a later task.\n")
	show := f.call(f.main, "", "show", "1")
	var plan domain.Plan
	wire, err := json.Marshal(show)
	if err != nil || json.Unmarshal(wire, &plan) != nil || !plan.Active || plan.Digest != hash || plan.Spec.Digest() != hash ||
		plan.Spec.ManifestHash != want.Digest() || !plan.KnowledgeManifest.Matches(want.Digest()) || plan.KnowledgeText != "" || plan.KnowledgeSource != nil {
		t.Fatalf("plan did not freeze the expected identities, reasons and budget: %s %v", wire, err)
	}
	// Reopen the stored plan through a new service process before launching.
	f.stop()
	f.start()
	dir := fixedKnowledgePair(t, want)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	c := pairCLI(t, ctx, f, f.main, "live-code", "1", hash, "--scripted")
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	c.Env = append(c.Env, "BEAN_EXECUTOR_TOKEN="+f.worker, "BEAN_OUTBOX="+filepath.Join(dir, "outbox"),
		"BEAN_TEST_CANARY="+filepath.Join(f.root, "private/unselected.md"), "PATH="+dir,
		"HOME="+os.Getenv("HOME"), "CODEX_HOME="+dir, "XDG_CACHE_HOME="+dir,
		"BEAN_GO="+goTool, "BEAN_GO_CACHE="+filepath.Join(cache, "go-build"))
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	var result live.Report
	if err != nil || json.Unmarshal(out, &result) != nil {
		mainFailure, _ := os.ReadFile(filepath.Join(dir, "pair-main-error.txt"))
		workerFailure, _ := os.ReadFile(filepath.Join(dir, "pair-worker-error.txt"))
		t.Fatalf("live-code: %s %v, stderr: %s, fixed main: %s, fixed worker: %s", out, err, &stderr, mainFailure, workerFailure)
	}
	d := result.Delivery
	if result.Main.Model != "fixed-program" || result.Worker.Model != "fixed-program" ||
		d.Run != 1 || d.Revision != 1 || d.Issue != 1 || d.Spec.ManifestHash != want.Digest() ||
		!d.KnowledgeManifest.Matches(want.Digest()) || d.AcceptedHash != d.OutputHash || d.AcceptedBy != "main" ||
		d.Tests == nil || d.Tests.Before.Exit != 1 || d.Tests.After.Exit != 0 || domain.Hash(d.File) != d.OutputHash {
		t.Fatal("unexpected result or synthetic acceptance", d.Delivery)
	}
	var reads []live.Event
	for _, event := range result.Events {
		if event.Action == "read_approved_knowledge" {
			reads = append(reads, event)
		}
	}
	if len(reads) != 2 {
		t.Fatal("expected two budgeted tool deliveries", reads)
	}
	for i, read := range reads {
		entry := want.Entries[i]
		if read.Alias != entry.Alias || read.Hash != entry.Digest || read.Level != "summary" || read.LayerHash != entry.SummaryHash || read.Bytes != len(summaries[i]) {
			t.Fatal("wrong exact version, layer or size in worker tool log", read)
		}
	}
	task, err := os.ReadFile(filepath.Join(dir, "worker-task.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{strings.TrimSpace(summaries[0]), strings.TrimSpace(summaries[1]), newer.Digest, private.Digest, "never approved", "Private material"} {
		if strings.Contains(string(task), text) || strings.Contains(string(out), text) {
			t.Fatal("note content or unselected source exposed outside a layer read")
		}
	}
	fileIs(t, f.root, d.ActualPath, string(d.File))
	fileIs(t, f.root, coding.Path, string(coding.Baseline))
	if got := manifestBytesUsed(t, f, d.Run); got != budget {
		t.Fatalf("used=%d, approved=%d", got, budget)
	}
	w := client.Client{Addr: f.addr, Token: f.worker}
	if _, err := w.ManifestLayer(ctx, d.Run, d.Attempt, choices[0].ProjectMarkdownReceipt, "summary"); err != domain.Missing {
		t.Fatal("finished attempt retained a read grant", err)
	}
	t.Logf("fixed sessions: run=%d issue=%d, manifest=%s, %s/v1=%s (%d bytes), %s/v1=%s (%d bytes), used=%d, delivered=%s", d.Run, d.Issue,
		want.Digest(), reads[0].Alias, reads[0].Hash, reads[0].Bytes, reads[1].Alias, reads[1].Hash, reads[1].Bytes, budget, d.OutputHash)
}

func TestProjectKnowledgePairBudgetAndScope(t *testing.T) {
	f := codingProject(t)
	other := codingProject(t)
	const summaryA = "Same size A.\n"
	const summaryB = "Same size B.\n"
	const bodyA = "# A\n\n" + summaryA
	a := savePairNote(t, f, "a", 0, bodyA)
	b := savePairNote(t, f, "b", 0, "# B\n\n"+summaryB)
	third := savePairNote(t, f, "third", 0, bodyA) // Equal bytes confer no authority for another alias.
	foreign := savePairNote(t, other, "b", 0, "# B from another project\n\nForeign.")
	choiceA := domain.KnowledgeChoice{ProjectMarkdownReceipt: a, Reason: "rule A"}
	choiceB := domain.KnowledgeChoice{ProjectMarkdownReceipt: b, Reason: "rule B"}
	budget := len(summaryA) + len(summaryB)
	owner := client.Client{Addr: f.addr, Token: f.owner}
	duplicate := domain.KnowledgePairDraft{Acceptor: "main", BudgetBytes: budget, Choices: []domain.KnowledgeChoice{choiceA, choiceA}}
	if _, err := owner.Call(t.Context(), "POST", "/v1/plans/ledger/knowledge-pair", duplicate); err != domain.Invalid {
		t.Fatal("server accepted two entries for one alias", err)
	}
	f.call(f.owner, "not_found", pairDraftArgs(budget, choiceA, domain.KnowledgeChoice{ProjectMarkdownReceipt: foreign, Reason: "foreign"})...)
	draft := f.call(f.owner, "", pairDraftArgs(budget, choiceA, choiceB)...)
	if draft["revision"] != 1.0 {
		t.Fatal("failed selection changed the revision counter")
	}
	planHash := draft["sha256"].(string)
	f.call(f.owner, "", "approve", "1", planHash)
	f.call(f.main, "", "delegate", "1", planHash)
	ctx := t.Context()
	w := client.Client{Addr: f.addr, Token: f.worker}
	var work domain.Work
	if err := w.Value(ctx, "POST", "/v1/runs/1/claim", nil, &work); err != nil || !work.KnowledgeManifest.Matches(work.Spec.ManifestHash) || work.KnowledgeManifest == nil {
		t.Fatal("claim lacked the manifest", err)
	}
	if _, err := w.ManifestLayer(ctx, 1, work.Attempt, a, "summary"); err != domain.Missing {
		t.Fatal("unstarted attempt could read a layer", err)
	}
	if _, err := w.StartWork(ctx, 1, work.Attempt, work.InputHash); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ManifestLayer(ctx, 1, work.Attempt, third, "summary"); err != domain.Missing {
		t.Fatal("digest equality let an unselected alias through", err)
	}
	if _, err := w.ManifestLayer(ctx, 1, work.Attempt, foreign, "summary"); err != domain.Missing {
		t.Fatal("foreign project version was read", err)
	}
	if _, err := w.Knowledge(ctx, 1, work.Attempt, a.Digest); err != domain.Missing {
		t.Fatal("legacy byte endpoint bypassed the pair budget", err)
	}
	main := client.Client{Addr: f.addr, Token: f.main}
	if _, err := main.ManifestLayer(ctx, 1, work.Attempt, a, "summary"); err != domain.Denied {
		t.Fatal("coordinator used the worker grant", err)
	}
	store, err := postgres.Open(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	wrongHost, err := project.Open(other.root)
	if err != nil {
		t.Fatal(err)
	}
	defer wrongHost.Close()
	if _, err := store.ReadManifestLayer(ctx, wrongHost, 1, work.Attempt, a, "summary"); err != domain.Denied {
		t.Fatal("mismatched project binding used a valid Run and Attempt", err)
	}
	if got, err := w.ManifestLayer(ctx, 1, work.Attempt, a, "summary"); err != nil || got.Text != summaryA || manifestBytesUsed(t, f, 1) != len(summaryA) {
		t.Fatal("first allowed read did not debit exact bytes", got, err)
	}
	f.stop()
	f.start()
	w.Addr = f.addr
	reads := make(chan error, 8)
	for i := range cap(reads) {
		go func(source domain.ProjectMarkdownReceipt) {
			_, err := w.ManifestLayer(ctx, 1, work.Attempt, source, "summary")
			reads <- err
		}([]domain.ProjectMarkdownReceipt{a, b}[i%2])
	}
	succeeded := 0
	for range cap(reads) {
		switch err := <-reads; err {
		case nil:
			succeeded++
		case domain.KnowledgeBudget:
		default:
			t.Fatal("unexpected concurrent read result", err)
		}
	}
	if succeeded != 1 || manifestBytesUsed(t, f, 1) != budget {
		t.Fatal("parallel reads from both notes exceeded the shared Run budget", succeeded)
	}
	if _, err := store.ReadManifestLayer(ctx, wrongHost, 1, work.Attempt, a, "summary"); err != domain.Denied {
		t.Fatal("mismatched project binding could see budget state", err)
	}
	f.call(f.main, "", "lost", "1", work.Attempt)
	if _, err := w.ManifestLayer(ctx, 1, work.Attempt, a, "summary"); err != domain.Missing {
		t.Fatal("lost attempt retained a read grant", err)
	}
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var exists bool
	if err = db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM bean_review_specs WHERE revision=1)
		OR EXISTS(SELECT FROM bean_task_specs WHERE revision=1)
		OR EXISTS(SELECT FROM bean_specs WHERE revision=1)`).Scan(&exists); err != nil || exists {
		t.Fatal("older servers could see a paired plan without enforcing its budget", err)
	}
	t.Logf("fixed clients: persisted=%d bytes, attempts=%d, granted=%d, over budget=%d, wrong binding and expired grant refused", budget, cap(reads), succeeded, cap(reads)-succeeded)
}

func fixedKnowledgePair(t *testing.T, manifest domain.KnowledgeManifest) string {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("testdata/fixed_knowledge_pair.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex"), append([]byte("#!"+python+" -I\n"), script...), 0700); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "auth.json", "{}")
	config, err := json.Marshal(map[string]any{"manifest": manifest})
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "expectation.json", string(config))
	return dir
}

func manifestBytesUsed(t *testing.T, f *fixture, run int) int {
	t.Helper()
	db, err := pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	var used int
	if err := db.QueryRow(t.Context(), "SELECT knowledge_bytes_used FROM bean_runs WHERE id=$1", run).Scan(&used); err != nil {
		t.Fatal(err)
	}
	return used
}
