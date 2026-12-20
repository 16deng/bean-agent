//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func TestProjectMarkdownMultipleSources(t *testing.T) {
	f := codingProject(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	worker := client.Client{Addr: f.addr, Token: f.worker}
	const original = "# Observations\n\nRAW_ATTEMPT_RECORD\n"
	const curated = "# 月份边界\r\n\r\n两个尝试都验证了半开区间。"
	plan, _ := codePlan(t, f)
	start := func(run int) domain.Work {
		t.Helper()
		f.call(f.main, "", "delegate", "1", plan.Digest)
		var work domain.Work
		if err := worker.Value(ctx, "POST", fmt.Sprintf("/v1/runs/%d/claim", run), nil, &work); err != nil {
			t.Fatal(err)
		}
		if _, err := worker.StartWork(ctx, run, work.Attempt, work.InputHash); err != nil {
			t.Fatal(err)
		}
		return work
	}
	appendNote := func(work domain.Work, key string) domain.WorkNoteRef {
		t.Helper()
		in := domain.WorkNoteInput{InputDigest: work.InputHash, Markdown: []byte(original), Digest: domain.Hash([]byte(original))}
		note, err := worker.AppendWorkNote(ctx, work.Run, work.Attempt, key, in)
		if err != nil {
			t.Fatal(err)
		}
		return note
	}
	first := appendNote(start(1), "observation-a")
	work := start(2)
	second := appendNote(work, "observation-b")
	if first.ID == second.ID || first.Digest != second.Digest || first.Issue == second.Issue || first.Attempt == second.Attempt {
		t.Fatal("expected two attempts with identical notes", first, second)
	}
	choose := func(note domain.WorkNoteRef) domain.WorkNoteSelection {
		return domain.WorkNoteSelection{Issue: note.Issue, ID: note.ID, Digest: note.Digest}
	}
	save := func(expected int, body string) domain.ProjectMarkdownSave {
		return domain.ProjectMarkdownSave{Expected: &expected, Content: []byte(body), Digest: domain.Hash([]byte(body))}
	}
	legacy, err := owner.CurateProjectMarkdown(ctx, "bounds", domain.ProjectMarkdownCuration{ProjectMarkdownSave: save(0, curated), Source: choose(first)})
	if err != nil || legacy.Version != 1 || legacy.Source != first {
		t.Fatal("legacy curation failed", legacy, err)
	}
	multi := domain.ProjectMarkdownMultiCuration{ProjectMarkdownSave: save(1, curated), Sources: []domain.WorkNoteSelection{choose(second), choose(first)}}
	bad := multi
	bad.Sources = slices.Clone(multi.Sources)
	bad.Sources[1].Issue = second.Issue
	if _, err := owner.CurateProjectMarkdownMany(ctx, "bounds", bad); !errors.Is(err, domain.Missing) {
		t.Fatal("invalid second source did not reject the request", err)
	}
	bad.Sources[1] = choose(second)
	if _, err := owner.Call(ctx, "POST", "/v1/threads/ledger/project-markdown/bounds/curate-many", bad); !errors.Is(err, domain.Invalid) {
		t.Fatal("server accepted duplicate work-note sources", err)
	}
	bad.Sources = make([]domain.WorkNoteSelection, domain.MaxProjectMarkdownSources+1)
	for i := range bad.Sources {
		bad.Sources[i] = domain.WorkNoteSelection{Issue: first.Issue, ID: int64(i + 1), Digest: first.Digest}
	}
	if _, err := owner.Call(ctx, "POST", "/v1/threads/ledger/project-markdown/bounds/curate-many", bad); !errors.Is(err, domain.Invalid) {
		t.Fatal("server accepted more sources than the supported bound", err)
	}
	if _, err := main.CurateProjectMarkdownMany(ctx, "bounds", multi); !errors.Is(err, domain.Denied) {
		t.Fatal("main published multiple sources", err)
	}

	all := []domain.WorkNoteSelection{choose(first), choose(second)}
	for len(all) < domain.MaxProjectMarkdownSources {
		all = append(all, choose(appendNote(work, fmt.Sprintf("boundary-%d", len(all)))))
	}
	big := strings.Repeat("a", domain.MaxProjectMarkdownBytes)
	last, err := owner.CurateProjectMarkdownMany(ctx, "full", domain.ProjectMarkdownMultiCuration{ProjectMarkdownSave: save(0, big), Sources: all})
	if err != nil || len(last.Sources) != domain.MaxProjectMarkdownSources || last.Digest != domain.Hash([]byte(big)) {
		t.Fatal("maximum request did not preserve its exact Markdown and sources", err)
	}

	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cli := func(token, stdin string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, prog, append([]string{"knowledge"}, args...)...)
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token}
		cmd.Stdin = strings.NewReader(stdin)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		got, err := cmd.Output()
		if err != nil {
			t.Fatalf("knowledge %s: %v %s", args[0], err, stderr.String())
		}
		return got
	}
	args := []string{"curate", "bounds", "1"}
	for _, source := range multi.Sources {
		args = append(args, strconv.Itoa(source.Issue), strconv.FormatInt(source.ID, 10), source.Digest)
	}
	var published domain.ProjectMarkdownLineage
	got := cli(f.owner, curated, args...)
	if err := json.Unmarshal(got, &published); err != nil || published.Version != 2 || published.Digest != legacy.Digest || !slices.Equal(published.Sources, []domain.WorkNoteRef{second, first}) {
		t.Fatalf("unexpected version and ordered provenance: %s (%v)", got, err)
	}
	if got := cli(f.owner, "", "read", "bounds", "2", published.Digest); string(got) != curated {
		t.Fatal("curation changed the exact Markdown")
	}
	if _, err := owner.ProjectMarkdownProvenance(ctx, published.ProjectMarkdownReceipt); !errors.Is(err, domain.Missing) {
		t.Fatal("single-source route returned an incomplete provenance", err)
	}
	if _, err := main.ProjectMarkdownSources(ctx, published.ProjectMarkdownReceipt); !errors.Is(err, domain.Denied) {
		t.Fatal("main saw unshared provenance", err)
	}

	draft := f.call(f.owner, "", "draft-code", "main", "--knowledge-version", "bounds", "2", published.Digest)
	f.call(f.owner, "", "approve", "2", draft["sha256"].(string))
	newer, err := owner.CurateProjectMarkdownMany(ctx, "bounds", domain.ProjectMarkdownMultiCuration{ProjectMarkdownSave: save(2, curated), Sources: []domain.WorkNoteSelection{choose(first), choose(second)}})
	if err != nil || newer.Version != 3 || !slices.Equal(newer.Sources, []domain.WorkNoteRef{first, second}) {
		t.Fatal("new version could not retain new source order", newer, err)
	}
	if _, err := main.ProjectMarkdownSources(ctx, newer.ProjectMarkdownReceipt); !errors.Is(err, domain.Denied) {
		t.Fatal("main saw an unshared version with bytes identical to the approved version", err)
	}
	if _, err := worker.ProjectMarkdownSources(ctx, published.ProjectMarkdownReceipt); !errors.Is(err, domain.Denied) {
		t.Fatal("worker could read curation provenance", err)
	}

	f.stop()
	f.start()
	got = cli(f.main, "", "sources", "bounds", "2", published.Digest)
	var reopened domain.ProjectMarkdownLineage
	if err := json.Unmarshal(got, &reopened); err != nil || reopened.ProjectMarkdownReceipt != published.ProjectMarkdownReceipt || !slices.Equal(reopened.Sources, published.Sources) || bytes.Contains(got, []byte("RAW_ATTEMPT_RECORD")) {
		t.Fatalf("reopened receipt changed the selected version or exposed raw bytes: %s (%v)", got, err)
	}
	owner.Addr = f.addr
	if one, err := owner.ProjectMarkdownProvenance(ctx, legacy.ProjectMarkdownReceipt); err != nil || one != legacy {
		t.Fatal("legacy single-source lookup changed", one, err)
	}
	if one, err := owner.ProjectMarkdownSources(ctx, legacy.ProjectMarkdownReceipt); err != nil || one.ProjectMarkdownReceipt != legacy.ProjectMarkdownReceipt || !slices.Equal(one.Sources, []domain.WorkNoteRef{first}) {
		t.Fatal("plural lookup did not include the existing single source", one, err)
	}
	db, err := postgres.Open(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var oldRows, currentRows int
	if err := db.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM bean_project_markdown_work_sources WHERE alias='bounds'),
		(SELECT count(*) FROM bean_project_markdown_sources WHERE alias='bounds')`).Scan(&oldRows, &currentRows); err != nil || oldRows != 1 || currentRows != 5 {
		t.Fatal("older services must see just the compatible single source", oldRows, currentRows, err)
	}
}
