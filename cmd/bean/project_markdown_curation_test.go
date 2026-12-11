//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func TestCuratedProjectMarkdownProvenance(t *testing.T) {
	f := codingProject(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	worker := client.Client{Addr: f.addr, Token: f.worker}
	start := func(run int) domain.Work {
		t.Helper()
		var w domain.Work
		if err := worker.Value(ctx, "POST", fmt.Sprintf("/v1/runs/%d/claim", run), nil, &w); err != nil {
			t.Fatal(err)
		}
		if _, err := worker.StartWork(ctx, w.Run, w.Attempt, w.InputHash); err != nil {
			t.Fatal(err)
		}
		return w
	}
	scope, _ := codePlan(t, f)
	f.call(f.main, "", "delegate", "1", scope.Digest)
	w := start(1)
	const original = "# Observations\r\n\r\nORIGINAL_WORK_RECORD_ONLY\r\n"
	const curated = "# 月份边界\r\n\r\n下个月第一天归入下个月。"
	appendNote := func(w domain.Work, key string) domain.WorkNoteRef {
		t.Helper()
		in := domain.WorkNoteInput{InputDigest: w.InputHash, Digest: domain.Hash([]byte(original)), Markdown: []byte(original)}
		n, err := worker.AppendWorkNote(ctx, w.Run, w.Attempt, key, in)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	first := appendNote(w, "observations")
	f.call(f.main, "", "delegate", "1", scope.Digest)
	second := appendNote(start(2), "same-text")
	if first.ID == second.ID || first.Digest != second.Digest || first.Attempt != w.Attempt || first.Issue == second.Issue || first.Run == second.Run || first.Attempt == second.Attempt {
		t.Fatal("invalid work record fixture", first, second)
	}
	makeReq := func(expected int, note domain.WorkNoteRef) domain.ProjectMarkdownCuration {
		return domain.ProjectMarkdownCuration{
			ProjectMarkdownSave: domain.ProjectMarkdownSave{Expected: &expected, Digest: domain.Hash([]byte(curated)), Content: []byte(curated)},
			Source:              domain.WorkNoteSelection{Issue: note.Issue, ID: note.ID, Digest: note.Digest},
		}
	}
	plain := saveMemory(t, f, "bounds", 0, "# Former note\n")
	if _, err := owner.ProjectMarkdownProvenance(ctx, plain); !errors.Is(err, domain.Missing) {
		t.Fatal("ordinary save got a work source", err)
	}
	req := makeReq(1, first)
	for _, token := range []client.Client{main, worker} {
		if _, err := token.CurateProjectMarkdown(ctx, "bounds", req); !errors.Is(err, domain.Denied) {
			t.Fatal("non-owner published a curated note", err)
		}
	}
	otherIssue := req
	otherIssue.Source.Issue = second.Issue
	otherDigest := req
	otherDigest.Source.Digest = domain.Hash([]byte("other work"))
	for _, wrong := range []domain.ProjectMarkdownCuration{otherIssue, otherDigest} {
		if _, err := owner.CurateProjectMarkdown(ctx, "bounds", wrong); !errors.Is(err, domain.Missing) {
			t.Fatal("curation resolved a mismatched source", err)
		}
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
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("knowledge %s: %v %s", args[0], err, stderr.String())
		}
		return out
	}
	var saved domain.CuratedProjectMarkdown
	got := cli(f.owner, curated, "curate", "bounds", "1", strconv.Itoa(first.Issue), strconv.FormatInt(first.ID, 10), first.Digest)
	if err := json.Unmarshal(got, &saved); err != nil || saved.Alias != "bounds" || saved.Version != 2 || saved.Digest != req.Digest || saved.Source != first {
		t.Fatalf("wrong curation receipt: %s (%v)", got, err)
	}
	if got := cli(f.owner, "", "read", "bounds", "2", saved.Digest); string(got) != curated {
		t.Fatal("curation did not preserve the editor's exact Markdown")
	}
	if _, err := owner.CurateProjectMarkdown(ctx, "bounds", req); !errors.Is(err, domain.Stale) {
		t.Fatal("stale curation did not use the established version guard", err)
	}

	type result struct {
		receipt domain.CuratedProjectMarkdown
		err     error
		note    domain.WorkNoteRef
	}
	races := make(chan result, 2)
	for _, note := range []domain.WorkNoteRef{first, second} {
		go func() {
			v, err := owner.CurateProjectMarkdown(ctx, "race", makeReq(0, note))
			races <- result{receipt: v, err: err, note: note}
		}()
	}
	r1, r2 := <-races, <-races
	if r1.err != nil {
		r1, r2 = r2, r1
	}
	if r1.err != nil || !errors.Is(r2.err, domain.Stale) || r1.receipt.Version != 1 || r1.receipt.Source != r1.note {
		t.Fatalf("concurrent curation did not keep exactly the winning source: %+v %+v", r1, r2)
	}
	if got, err := owner.ProjectMarkdownProvenance(ctx, r1.receipt.ProjectMarkdownReceipt); err != nil || got != r1.receipt {
		t.Fatal("winning provenance did not persist", got, err)
	}

	selected := saved.ProjectMarkdownReceipt
	for _, token := range []client.Client{main, worker} {
		if _, err := token.ProjectMarkdownProvenance(ctx, selected); !errors.Is(err, domain.Denied) {
			t.Fatal("private curated lineage was exposed", err)
		}
	}
	draft := f.call(f.owner, "", "draft-code", "main", "--knowledge-version", saved.Alias, "2", saved.Digest)
	if _, err := main.ProjectMarkdownProvenance(ctx, selected); !errors.Is(err, domain.Denied) {
		t.Fatal("unapproved draft shared curation source", err)
	}
	f.call(f.owner, "", "approve", "2", draft["sha256"].(string))
	f.call(f.main, "", "delegate", "2", draft["sha256"].(string))
	reader := start(3)
	if reader.KnowledgeSource == nil || *reader.KnowledgeSource != selected {
		t.Fatal("claim lost the curated version receipt", reader.KnowledgeSource)
	}
	if note, err := worker.Knowledge(ctx, reader.Run, reader.Attempt, saved.Digest); err != nil || note.Text != curated {
		t.Fatal("worker did not receive the pinned curated text", err)
	}
	if _, err := worker.Knowledge(ctx, reader.Run, reader.Attempt, first.Digest); !errors.Is(err, domain.Missing) {
		t.Fatal("worker's note grant exposed the original work record", err)
	}
	private, err := owner.CurateProjectMarkdown(ctx, "bounds", makeReq(2, second))
	if err != nil || private.Digest != saved.Digest || private.Version != 3 || private.Source != second {
		t.Fatal("later curated version lost distinct provenance", private, err)
	}
	if _, err := main.ProjectMarkdownProvenance(ctx, private.ProjectMarkdownReceipt); !errors.Is(err, domain.Denied) {
		t.Fatal("sharing the same bytes exposed a different version", err)
	}
	page, err := main.SearchProjectMarkdown(ctx, domain.ProjectMarkdownSearch{Query: "月份边界"})
	if err != nil || len(page.Entries) != 1 || page.Entries[0] != selected {
		t.Fatal("curated note could not be rediscovered as the shared version", page, err)
	}
	if _, err := worker.ProjectMarkdownProvenance(ctx, selected); !errors.Is(err, domain.Denied) {
		t.Fatal("worker could look up project provenance", err)
	}

	f.stop()
	f.start()
	owner.Addr = f.addr
	var reopened domain.CuratedProjectMarkdown
	got = cli(f.main, "", "source", "bounds", "2", selected.Digest)
	if err := json.Unmarshal(got, &reopened); err != nil || reopened != saved || bytes.Contains(got, []byte("ORIGINAL_WORK_RECORD_ONLY")) {
		t.Fatalf("source receipt did not survive restart or disclosed raw text: %s (%v)", got, err)
	}
	s, err := postgres.Open(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	foreign, err := project.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	if _, err := s.CurateProjectMarkdown(ctx, "owner", foreign, "foreign", makeReq(0, first)); !errors.Is(err, domain.Denied) {
		t.Fatal("foreign project root could publish from this record", err)
	}
	if _, err := s.ProjectMarkdownProvenance(ctx, "owner", foreign, selected); !errors.Is(err, domain.Denied) {
		t.Fatal("foreign project root could view this provenance", err)
	}
	newMain := rand.Text() + rand.Text()
	if _, err := owner.Call(ctx, "POST", "/v1/threads/ledger/main", domain.MainHandoff{ExpectedEpoch: 1, Name: "curation-main", Digest: domain.Hash([]byte(newMain))}); err != nil {
		t.Fatal(err)
	}
	root, err := project.Open(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	oldDigest := domain.Hash([]byte(f.main))
	stale := postgres.WithMainCredential(ctx, oldDigest, oldDigest)
	if _, err := s.ProjectMarkdownProvenance(stale, "main", root, selected); !errors.Is(err, domain.Denied) {
		t.Fatal("a previously authenticated prior main received the provenance", err)
	}
	if got, err := (client.Client{Addr: f.addr, Token: newMain}).ProjectMarkdownProvenance(ctx, selected); err != nil || got != saved {
		t.Fatal("current main lost the approved source after handoff", got, err)
	}
}
