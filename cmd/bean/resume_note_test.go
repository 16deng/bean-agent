//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/jackc/pgx/v5"
)

func TestResumeCodeWithPinnedProjectNote(t *testing.T) {
	f := codingProject(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	sandbox := fixedResumeWorker(t)
	cmd := func(token string, args ...string) *exec.Cmd {
		c := exec.CommandContext(ctx, prog, args...)
		c.Dir = f.root
		c.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token,
			"BEAN_EXECUTOR_TOKEN=" + f.worker, "BEAN_OUTBOX=" + filepath.Join(sandbox, "outbox"),
			"BEAN_TEST_CANARY=" + filepath.Join(f.root, "private/unselected.md"), "PATH=" + sandbox,
			"HOME=" + os.Getenv("HOME"), "CODEX_HOME=" + sandbox, "XDG_CACHE_HOME=" + sandbox, "BEAN_GO=" + goTool,
			"BEAN_GO_CACHE=" + filepath.Join(cache, "go-build")}
		return c
	}
	const summary = "Month one includes the first day.\r\n"
	const first = "# Month boundary\r\n\r\n" + summary + "\r\nDetail of edition one.\r\n"
	const second = "# New rule\n\nDifferent saved version.\n"
	const unselected = "Unselected project note.\n"
	save := func(alias string, previous int, body string) domain.ProjectMarkdownReceipt {
		t.Helper()
		c := cmd(f.owner, "knowledge", "save", alias, strconv.Itoa(previous))
		c.Stdin = strings.NewReader(body)
		out, err := c.CombinedOutput()
		var got domain.ProjectMarkdownReceipt
		if err != nil || json.Unmarshal(out, &got) != nil || got != (domain.ProjectMarkdownReceipt{Alias: alias, Version: previous + 1, Digest: domain.Hash([]byte(body))}) {
			t.Fatalf("save %s: %s %v", alias, out, err)
		}
		return got
	}
	source := save("monthly-guide", 0, first)
	p := f.call(f.owner, "", "draft-code", "main", "--knowledge-version", source.Alias, "1", source.Digest, "--review-owner")
	planHash := p["sha256"].(string)
	f.call(f.owner, "", "approve", "1", planHash)
	newer := save(source.Alias, source.Version, second)
	private := save("unselected", 0, unselected)
	issue := int(f.call(f.main, "", "delegate", "1", planHash)["issue_id"].(float64))
	worker := client.Client{Addr: f.addr, Token: f.worker}
	main := client.Client{Addr: f.addr, Token: f.main}
	var old domain.Work
	if err := worker.Value(ctx, "POST", "/v1/runs/1/claim", nil, &old); err != nil || old.KnowledgeSource == nil || *old.KnowledgeSource != source {
		t.Fatal("original claim did not carry the approved receipt", err)
	}
	if _, err := worker.StartWork(ctx, old.Run, old.Attempt, old.InputHash); err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{newer.Digest, private.Digest} {
		if _, err := worker.Knowledge(ctx, old.Run, old.Attempt, hash); err != domain.Missing {
			t.Fatal("worker read an unselected note", err)
		}
	}
	_, pid, partial := stoppedCodingFixture(t, old.Input, "incomplete")
	f.call(f.main, "", "lost", "1", old.Attempt)
	reject := func(attempt, budget string, want domain.Fault) {
		t.Helper()
		c := cmd(f.main, "resume-code", "1", attempt)
		c.Env = append(c.Env, "BEAN_KNOWLEDGE_BUDGET_BYTES="+budget)
		if out, err := c.CombinedOutput(); err == nil || strings.TrimSpace(string(out)) != want.Error() {
			t.Fatalf("resume-code should report %s: %s %v", want, out, err)
		}
	}
	reject(old.Attempt, "1", domain.WrongState)
	basis := fmt.Sprintf("fixed worker PID %d exited; partial source SHA-256 %s", pid, domain.Hash(partial))
	check := []string{"retry-checked", "1", old.Attempt, old.InputHash, "--stopped", basis}
	f.call(f.main, "scope_denied", check...)
	next := f.call(f.owner, "", check...)["next_attempt_id"].(string)
	reject(old.Attempt, "1", domain.WrongAttempt)
	for _, attempt := range []string{old.Attempt, next} {
		if _, err := worker.Knowledge(ctx, old.Run, attempt, source.Digest); err != domain.Missing {
			t.Fatal("stopped or unstarted attempt read pinned note", err)
		}
	}
	reject(next, "invalid", domain.Invalid)
	if v, err := main.InspectRun(ctx, old.Run); err != nil || v.RunState != "retry_ready" || v.Attempt != next {
		t.Fatal("invalid budget consumed the reservation", err, v.RunState)
	}

	fixture, err := json.Marshal(map[string]any{"source": source, "run": old.Run, "attempt": next,
		"summary_bytes": len(summary), "summary_digest": domain.Hash([]byte(summary))})
	if err != nil {
		t.Fatal(err)
	}
	put(t, sandbox, "expectation.json", string(fixture))
	c := cmd(f.main, "resume-code", "1", next)
	c.Env = append(c.Env, "BEAN_KNOWLEDGE_BUDGET_BYTES="+strconv.Itoa(len(summary)))
	raw, err := c.CombinedOutput()
	var result live.ResumeReport
	if err != nil || json.Unmarshal(raw, &result) != nil {
		fixtureError, _ := os.ReadFile(filepath.Join(sandbox, "worker-error.txt"))
		t.Fatalf("resume-code: %s %v, fixed worker: %s", raw, err, fixtureError)
	}
	delivery := result.Delivery
	if result.Worker.Model != "fixed-program" || result.KnowledgeSource == nil || *result.KnowledgeSource != source ||
		delivery.Run != old.Run || delivery.Issue != issue || delivery.Attempt != next || delivery.Revision != 1 || delivery.InputHash != old.InputHash ||
		delivery.RunState != "succeeded" || delivery.IssueState != "awaiting_acceptance" || delivery.AcceptedBy != "" ||
		delivery.ActualPath != domain.CodingFile(old.Run) || delivery.Tests == nil || delivery.Tests.Before.Exit != 1 || delivery.Tests.After.Exit != 0 {
		t.Fatalf("replacement receipt: %+v", result)
	}
	workerContext, err := os.ReadFile(filepath.Join(sandbox, "worker-context.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{strings.TrimSpace(summary), "Detail of edition one.", "Different saved version.", strings.TrimSpace(unselected), newer.Digest, private.Digest} {
		if strings.Contains(string(raw), text) || strings.Contains(string(workerContext), text) {
			t.Fatal("worker context or terminal output leaked note content or an unselected digest")
		}
	}
	good := bytes.Replace(old.Input, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	fileIs(t, f.root, delivery.ActualPath, string(good))
	fileIs(t, f.root, coding.Path, string(old.Input))
	f.call(f.main, "review_required", "accept", "1", delivery.OutputHash)
	reject(next, "1", domain.WrongState)
	v, err := main.InspectRun(ctx, old.Run)
	if err != nil || v.Issue != delivery.Issue || v.AcceptedBy != "" || v.KnowledgeSource == nil || *v.KnowledgeSource != source ||
		domain.Hash(v.File) != delivery.OutputHash || len(v.RetryChecks) != 1 || v.RetryChecks[0].Evidence != basis || v.RetryChecks[0].Previous != old.Attempt || v.RetryChecks[0].By != "owner" {
		t.Fatal("delivery lost its original approval or check", err)
	}
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var started, delivered int
	if err = db.QueryRow(ctx, "SELECT count(*) FILTER(WHERE kind='started'), count(*) FILTER(WHERE kind='delivered') FROM bean_events WHERE run_id=$1", old.Run).Scan(&started, &delivered); err != nil || started != 2 || delivered != 1 {
		t.Fatal("same Run must have two starts and one delivery", started, delivered, err)
	}
	if f.call(f.main, "", "status")["run_count"] != 1.0 {
		t.Fatal("resume created an extra Run")
	}
	t.Logf("fixed workers: previous_pid=%d run=%d issue=%d old=%s next=%s note=%s/v%d sha256=%s summary_bytes=%d summary_sha256=%s actual_path=%s actual_sha256=%s starts=%d deliveries=%d awaiting_acceptance=true", pid, old.Run, delivery.Issue, old.Attempt, next, source.Alias, source.Version, source.Digest, len(summary), domain.Hash([]byte(summary)), delivery.ActualPath, delivery.OutputHash, started, delivered)
}

func fixedResumeWorker(t *testing.T) string {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("testdata/fixed_resume_worker.py")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex"), append([]byte("#!"+python+" -I\n"), script...), 0700); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "auth.json", "{}")
	return dir
}
