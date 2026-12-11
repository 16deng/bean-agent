//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func TestProjectMarkdownPrepareCuration(t *testing.T) {
	f := codingProject(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	worker := client.Client{Addr: f.addr, Token: f.worker}
	scope, _ := codePlan(t, f)
	f.call(f.main, "", "delegate", "1", scope.Digest)
	var work domain.Work
	if err := worker.Value(ctx, "POST", "/v1/runs/1/claim", nil, &work); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.StartWork(ctx, work.Run, work.Attempt, work.InputHash); err != nil {
		t.Fatal(err)
	}
	appendNote := func(key, body string) domain.WorkNoteRef {
		t.Helper()
		in := domain.WorkNoteInput{InputDigest: work.InputHash, Digest: domain.Hash([]byte(body)), Markdown: []byte(body)}
		receipt, err := worker.AppendWorkNote(ctx, work.Run, work.Attempt, key, in)
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	first := appendNote("observed-bounds", "# Findings\r\n\r\nUse a half-open interval.\r\n\tRetain <example>\x00as text.\r\n\r\nFULL_RECORD_TAIL\r\n")
	second := appendNote("title-only", "# 账本边界 👩‍💻 ❤️\u2029")
	third := appendNote("invisible-summary", "# 保留标题\n\n\uFEFF\x00\uFE0F\n")
	selected := func(n domain.WorkNoteRef) domain.WorkNoteSelection {
		return domain.WorkNoteSelection{Issue: n.Issue, ID: n.ID, Digest: n.Digest}
	}
	req := domain.ProjectMarkdownPreparation{Title: "月报 [摘录] <notes>", Sources: []domain.WorkNoteSelection{selected(first), selected(second), selected(third)}}
	prepared, err := main.PrepareProjectMarkdown(ctx, req)
	if err != nil || !slices.Equal(prepared.Sources, []domain.WorkNoteRef{first, second, third}) {
		t.Fatal("incorrect prepared sources", prepared.Sources, err)
	}
	text := string(prepared.Content)
	for _, want := range []string{
		"# 月报 \\[摘录\\] \\<notes\\>\n\n",
		"    Note 1. Use a half-open interval. Retain <example> as text.\n",
		"    Note 2. # 账本边界 👩‍💻 ❤️\n",
		"    Note 3. # 保留标题\n",
		"\n## Sources\n\n",
		fmt.Sprintf("Note 1 · Issue %d · Run %d · Attempt `%s` · Work note %d · SHA-256 `%s`", first.Issue, first.Run, first.Attempt, first.ID, first.Digest),
		fmt.Sprintf("Work note %d · SHA-256 `%s`", second.ID, second.Digest),
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("draft missing %q: %q", want, text)
		}
	}
	if strings.Contains(text, "FULL_RECORD_TAIL") || bytes.IndexByte(prepared.Content, 0) != -1 || domain.Hash(prepared.Content) != prepared.Digest {
		t.Fatal("draft included the full note, an invalid byte, or a wrong digest")
	}
	if _, err := worker.PrepareProjectMarkdown(ctx, req); !errors.Is(err, domain.Denied) {
		t.Fatal("worker could prepare project knowledge", err)
	}
	for _, title := range []string{"\uFEFF", "\uFE0F", "\u115F", "\u2800"} {
		invisibleTitle := req
		invisibleTitle.Title = title
		if _, err := main.PrepareProjectMarkdown(ctx, invisibleTitle); !errors.Is(err, domain.Invalid) {
			t.Fatalf("prepare accepted an invisible title %q: %v", title, err)
		}
	}
	bad := req
	bad.Sources = slices.Clone(req.Sources)
	bad.Sources[1].Digest = domain.Hash([]byte("another record"))
	if got, err := main.PrepareProjectMarkdown(ctx, bad); !errors.Is(err, domain.Missing) || len(got.Content) != 0 {
		t.Fatal("wrong second source returned a partial draft", got.Digest, err)
	}
	if page, err := owner.SearchProjectMarkdown(ctx, domain.ProjectMarkdownSearch{}); err != nil || len(page.Entries) != 0 {
		t.Fatal("preparing a draft published a library version", page, err)
	}
	if stats := f.call(f.main, "", "status"); stats["run_count"] != 1.0 || stats["approval_count"] != 1.0 {
		t.Fatal("preparing a draft changed discussion state", stats)
	}

	large := req
	large.Sources = slices.Clone(req.Sources)
	largeBody := "# Observations\n\n" + strings.Repeat("界", 2700)
	for len(large.Sources) < domain.MaxProjectMarkdownSources {
		large.Sources = append(large.Sources, selected(appendNote(fmt.Sprintf("large-%d", len(large.Sources)), largeBody)))
	}
	wide, err := owner.PrepareProjectMarkdown(ctx, large)
	if err != nil || len(wide.Sources) != domain.MaxProjectMarkdownSources || len(wide.Content) > domain.MaxProjectMarkdownBytes || !utf8.Valid(wide.Content) || !bytes.Contains(wide.Content, []byte("…")) {
		t.Fatal("large draft exceeded its byte budget or lost sources", len(wide.Content), err)
	}
	for i, source := range large.Sources {
		line := fmt.Sprintf("Work note %d · SHA-256 `%s`", source.ID, source.Digest)
		if !bytes.Contains(wide.Content, []byte(line)) || !source.Matches(wide.Sources[i]) {
			t.Fatal("draft budget removed or reordered source metadata", source.ID)
		}
	}
	spec := domain.CodingSpec("main")
	spec.KnowledgeHash = wide.Digest
	if err := (domain.DraftInput{Spec: spec, KnowledgeBytes: wide.Content}).Validate(); err != nil {
		t.Fatal("prepared draft could not be selected into a task", err)
	}

	f.stop()
	f.start()
	owner.Addr = f.addr
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"knowledge", "prepare", req.Title}
	for _, source := range req.Sources {
		args = append(args, strconv.Itoa(source.Issue), strconv.FormatInt(source.ID, 10), source.Digest)
	}
	cmd := exec.CommandContext(ctx, prog, args...)
	cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + f.main}
	got, err := cmd.Output()
	if err != nil || !bytes.Equal(got, prepared.Content) {
		t.Fatalf("CLI draft changed after restart: %v %q", err, got)
	}
	expected := 0
	saved, err := owner.CurateProjectMarkdownMany(ctx, "intervals", domain.ProjectMarkdownMultiCuration{
		ProjectMarkdownSave: domain.ProjectMarkdownSave{Expected: &expected, Content: got, Digest: domain.Hash(got)},
		Sources:             req.Sources,
	})
	if err != nil || saved.Version != 1 || saved.Digest != prepared.Digest || !slices.Equal(saved.Sources, prepared.Sources) {
		t.Fatal("owner could not publish the prepared draft with its exact sources", saved, err)
	}
	plan := f.call(f.owner, "", "draft-code", "main", "--knowledge-version", "intervals", "1", saved.Digest)
	if plan["knowledge_text"] != string(prepared.Content) {
		t.Fatal("plan lost the prepared Markdown")
	}
	f.call(f.owner, "", "approve", "2", plan["sha256"].(string))

	db, err := postgres.Open(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	foreign, err := project.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	if _, err := db.PrepareProjectMarkdown(ctx, "owner", foreign, req); !errors.Is(err, domain.Denied) {
		t.Fatal("another project's host could prepare these notes", err)
	}
	newMain := rand.Text() + rand.Text()
	if _, err := owner.Call(ctx, "POST", "/v1/threads/ledger/main", domain.MainHandoff{ExpectedEpoch: 1, Name: "prep-main", Digest: domain.Hash([]byte(newMain))}); err != nil {
		t.Fatal(err)
	}
	root, err := project.Open(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	oldDigest := domain.Hash([]byte(f.main))
	if _, err := db.PrepareProjectMarkdown(postgres.WithMainCredential(ctx, oldDigest, oldDigest), "main", root, req); !errors.Is(err, domain.Denied) {
		t.Fatal("prior authenticated main prepared a draft", err)
	}
	if got, err := (client.Client{Addr: f.addr, Token: newMain}).PrepareProjectMarkdown(ctx, req); err != nil || !bytes.Equal(got.Content, prepared.Content) || !slices.Equal(got.Sources, prepared.Sources) {
		t.Fatal("current main could not reproduce the exact draft", err)
	}
}
