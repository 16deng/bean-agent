package postgres

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func workflowNoteSave(expected int, body string) domain.ProjectMarkdownSave {
	content := []byte(body)
	return domain.ProjectMarkdownSave{Expected: &expected, Digest: domain.Hash(content), Content: content}
}

func publishWorkflowNoteFixture(t *testing.T, s *Store, project, alias string, expected int, body string) domain.ProjectMarkdownReceipt {
	t.Helper()
	save := workflowNoteSave(expected, body)
	receipt, err := s.PublishWorkflowNote(t.Context(), "owner", project, alias, save)
	want := domain.ProjectMarkdownReceipt{Alias: alias, Version: expected + 1, Digest: save.Digest}
	if err != nil || receipt != want {
		t.Fatalf("publish %s/%s: %+v (%v), want %+v", project, alias, receipt, err, want)
	}
	return receipt
}

func TestWorkflowNotePublicationAndExactRead(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	body := strings.Repeat("界", 2730) + "\r\n"
	if len(body) != domain.MaxProjectMarkdownBytes {
		t.Fatal("fixture must be exactly the Markdown byte limit")
	}
	save := workflowNoteSave(0, body)
	wrongDigest := save
	wrongDigest.Digest = domain.Hash([]byte("different bytes"))
	missingExpected := save
	missingExpected.Expected = nil
	for _, tc := range []struct {
		name, actor, project, alias string
		save                        domain.ProjectMarkdownSave
		want                        domain.Fault
	}{
		{"main", "main", workflowProject, "guide", save, domain.Denied},
		{"device", "device:worker", workflowProject, "guide", save, domain.Denied},
		{"missing project", "owner", "proj_missing", "guide", save, domain.Missing},
		{"invalid project", "owner", "../project", "guide", save, domain.Invalid},
		{"invalid alias", "owner", workflowProject, "../guide", save, domain.Invalid},
		{"wrong digest", "owner", workflowProject, "guide", wrongDigest, domain.Invalid},
		{"over byte limit", "owner", workflowProject, "guide", workflowNoteSave(0, body+"x"), domain.Invalid},
		{"invalid UTF-8", "owner", workflowProject, "guide", workflowNoteSave(0, "\xff"), domain.Invalid},
		{"embedded NUL", "owner", workflowProject, "guide", workflowNoteSave(0, "a\x00b"), domain.Invalid},
		{"blank", "owner", workflowProject, "guide", workflowNoteSave(0, "\t\r\n"), domain.Invalid},
		{"required expectation", "owner", workflowProject, "guide", missingExpected, domain.Invalid},
		{"expectation overflow", "owner", workflowProject, "guide", workflowNoteSave(domain.MaxProjectMarkdownVersion, body), domain.Invalid},
		{"expectation ahead", "owner", workflowProject, "guide", workflowNoteSave(1, body), domain.Stale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.PublishWorkflowNote(t.Context(), tc.actor, tc.project, tc.alias, tc.save); err != tc.want {
				t.Fatalf("publication: %v, want %v", err, tc.want)
			}
		})
	}
	first := publishWorkflowNoteFixture(t, s, workflowProject, "guide", 0, body)
	second := publishWorkflowNoteFixture(t, s, workflowProject, "guide", 1, "New draft for the handbook")
	third := publishWorkflowNoteFixture(t, s, workflowProject, "guide", 2, "New draft for the handbook")
	if second.Digest != third.Digest || second.Version == third.Version {
		t.Fatalf("different expectations must preserve distinct versions for identical bytes: %+v, %+v", second, third)
	}
	if replay := publishWorkflowNoteFixture(t, s, workflowProject, "guide", 0, body); replay != first {
		t.Fatalf("replay: %+v does not match original %+v", replay, first)
	}
	if _, err := s.PublishWorkflowNote(ctx, "owner", workflowProject, "guide", workflowNoteSave(0, "Conflicting replay")); err != domain.Stale {
		t.Fatalf("different payload at same expectation: %v", err)
	}
	note, err := s.WorkflowNote(ctx, "owner", workflowProject, first.Alias, first.Version)
	if err != nil || note.ProjectMarkdownReceipt != first || string(note.Content) != body {
		t.Fatalf("first version: %+v, %d bytes (%v)", note.ProjectMarkdownReceipt, len(note.Content), err)
	}
	for _, actor := range []string{"main", "device:worker"} {
		if _, err := s.WorkflowNote(ctx, actor, workflowProject, first.Alias, first.Version); err != domain.Denied {
			t.Fatalf("%s exact read: %v", actor, err)
		}
	}
	if _, err := s.WorkflowNote(ctx, "owner", otherWorkflowProject, first.Alias, first.Version); err != domain.Missing {
		t.Fatalf("exact read in another project: %v", err)
	}
	if _, err := s.WorkflowNote(ctx, "owner", workflowProject, first.Alias, 0); err != domain.Invalid {
		t.Fatalf("implicit latest read: %v", err)
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_notes WHERE created_by='owner' AND source_json='{}'`); count != 3 {
		t.Fatalf("expected three manual owner publications, got %d", count)
	}
	for _, table := range []string{"bean_v2_shared_notes", "bean_project_markdown", "bean_events"} {
		if count := workflowPlanCount(t, s, "SELECT count(*) FROM "+table); count != 0 {
			t.Fatalf("publication changed %d rows in %s", count, table)
		}
	}
}

func TestWorkflowNoteSearchApprovedProjectVersions(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	bootstrap := domain.Hash([]byte("fixture bootstrap credential"))
	activeMain := WithMainCredential(ctx, bootstrap, bootstrap)
	const original = "Guide historique à 10%"
	const revised = "New private edition"
	const companion = "Reference title"
	first := publishWorkflowNoteFixture(t, s, workflowProject, "guide", 0, original)
	second := publishWorkflowNoteFixture(t, s, workflowProject, "guide", 1, revised)
	ref := publishWorkflowNoteFixture(t, s, workflowProject, "reference", 0, companion)
	otherFirst := publishWorkflowNoteFixture(t, s, otherWorkflowProject, "guide", 0, original)
	otherSecret := publishWorkflowNoteFixture(t, s, otherWorkflowProject, "other-only", 0, "Another project title")
	if otherFirst != first {
		t.Fatal("fixture needs identical alias/version/hash across projects")
	}
	entry := func(note domain.ProjectMarkdownReceipt) domain.KnowledgeEntry {
		// Each fixture body is a single title line.
		return domain.KnowledgeEntry{KnowledgeChoice: domain.KnowledgeChoice{ProjectMarkdownReceipt: note, Reason: "Use as reference"}, TitleHash: note.Digest}
	}
	draft := func(project string, one, two domain.ProjectMarkdownReceipt) domain.WorkflowPlan {
		t.Helper()
		spec := workflowPlanFixture()
		spec.Issues[0].KnowledgeManifest = &domain.KnowledgeManifest{BudgetBytes: 1024, Entries: []domain.KnowledgeEntry{entry(one), entry(two)}}
		return draftWorkflowPlanFixture(t, s, project, spec)
	}
	assertSearch := func(searchCtx context.Context, actor, project, query string, entries ...domain.ProjectMarkdownReceipt) {
		t.Helper()
		page, err := s.SearchWorkflowNotes(searchCtx, actor, project, domain.ProjectMarkdownSearch{Query: query})
		if err != nil || !slices.Equal(page.Entries, entries) || page.NextAfter != "" {
			t.Fatalf("%s search %s for %q: %+v (%v), want %+v", actor, project, query, page, err, entries)
		}
	}
	oldPlan := draft(workflowProject, first, ref)
	assertSearch(activeMain, "main", workflowProject, "")
	assertSearch(ctx, "owner", workflowProject, "", second, ref)
	assertSearch(ctx, "owner", workflowProject, "historique")
	approveWorkflowPlanFixture(t, s, oldPlan)
	assertSearch(activeMain, "main", workflowProject, "", first, ref)
	assertSearch(activeMain, "main", workflowProject, "à 10%", first)
	assertSearch(activeMain, "main", workflowProject, "private")
	assertSearch(activeMain, "main", workflowProject, "%", first)
	assertSearch(activeMain, "main", workflowProject, "ref", ref)
	assertSearch(activeMain, "main", otherWorkflowProject, "")
	if _, err := s.WorkflowNote(activeMain, "main", workflowProject, first.Alias, first.Version); err != domain.Denied {
		t.Fatalf("shared version permitted a full main read: %v", err)
	}
	if _, err := s.WorkflowNote(ctx, "device:worker", workflowProject, first.Alias, first.Version); err != domain.Denied {
		t.Fatalf("shared version permitted a full device read: %v", err)
	}
	approveWorkflowPlanFixture(t, s, draft(otherWorkflowProject, otherFirst, otherSecret))
	assertSearch(activeMain, "main", otherWorkflowProject, "", otherFirst, otherSecret)
	assertSearch(activeMain, "main", workflowProject, "other-only")
	newPlan := draft(workflowProject, second, ref)
	assertSearch(activeMain, "main", workflowProject, "", first, ref)
	approveWorkflowPlanFixture(t, s, newPlan)
	third := publishWorkflowNoteFixture(t, s, workflowProject, "guide", 2, revised)
	approveWorkflowPlanFixture(t, s, draftWorkflowPlanFixture(t, s, workflowProject, workflowPlanFixture()))
	assertSearch(activeMain, "main", workflowProject, "", second, ref)
	assertSearch(activeMain, "main", workflowProject, "historique")
	assertSearch(ctx, "owner", workflowProject, "", third, ref)
	if _, err := s.SearchWorkflowNotes(ctx, "device:worker", workflowProject, domain.ProjectMarkdownSearch{}); err != domain.Denied {
		t.Fatalf("device index: %v", err)
	}
	if _, err := s.SearchWorkflowNotes(ctx, "owner", "proj_missing", domain.ProjectMarkdownSearch{}); err != domain.Missing {
		t.Fatalf("unregistered project index: %v", err)
	}
	next := domain.Hash([]byte("fixture replacement credential"))
	if _, err := s.ReplaceMain(ctx, "owner", bootstrap, domain.MainHandoff{ExpectedEpoch: 1, Name: "next-main", Digest: next}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SearchWorkflowNotes(activeMain, "main", workflowProject, domain.ProjectMarkdownSearch{}); err != domain.Denied {
		t.Fatalf("old main index after credential replacement: %v", err)
	}
	assertSearch(WithMainCredential(ctx, next, bootstrap), "main", workflowProject, "", second, ref)
}

func TestWorkflowNoteSearchPaginatesMatchingAliases(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	publishWorkflowNoteFixture(t, s, workflowProject, "a-unmatched", 0, "Excluded")
	var expected []domain.ProjectMarkdownReceipt
	for i := range domain.ProjectMarkdownPageSize + 2 {
		expected = append(expected, publishWorkflowNoteFixture(t, s, workflowProject, fmt.Sprintf("note-%02d", i), 0, "Matching body"))
	}
	page, err := s.SearchWorkflowNotes(ctx, "owner", workflowProject, domain.ProjectMarkdownSearch{Query: "Matching"})
	if err != nil || !slices.Equal(page.Entries, expected[:domain.ProjectMarkdownPageSize]) || page.NextAfter != expected[domain.ProjectMarkdownPageSize-1].Alias {
		t.Fatalf("first page: %+v (%v)", page, err)
	}
	page, err = s.SearchWorkflowNotes(ctx, "owner", workflowProject, domain.ProjectMarkdownSearch{Query: "Matching", After: page.NextAfter})
	if err != nil || !slices.Equal(page.Entries, expected[domain.ProjectMarkdownPageSize:]) || page.NextAfter != "" {
		t.Fatalf("last page: %+v (%v)", page, err)
	}
	for _, invalid := range []domain.ProjectMarkdownSearch{{After: "../cursor"}, {Query: strings.Repeat("界", 86)}, {Query: "\x00"}} {
		if _, err := s.SearchWorkflowNotes(ctx, "owner", workflowProject, invalid); err != domain.Invalid {
			t.Fatalf("invalid search %+v: %v", invalid, err)
		}
	}
}

func TestWorkflowNoteConcurrentExpectedVersions(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const concurrent = 12
	type result struct {
		save    domain.ProjectMarkdownSave
		receipt domain.ProjectMarkdownReceipt
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, concurrent)
	for i := range concurrent {
		go func() {
			save := workflowNoteSave(0, fmt.Sprintf("Concurrent candidate %d", i%2))
			<-start
			receipt, err := s.PublishWorkflowNote(ctx, "owner", workflowProject, "guide", save)
			results <- result{save, receipt, err}
		}()
	}
	var replies []result
	var winner domain.ProjectMarkdownReceipt
	close(start)
	for range concurrent {
		select {
		case reply := <-results:
			replies = append(replies, reply)
			if reply.err == nil {
				winner = reply.receipt
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if winner.Version != 1 || winner.Alias != "guide" {
		t.Fatalf("no valid publication receipt: %+v", winner)
	}
	for _, reply := range replies {
		if reply.save.Digest == winner.Digest {
			if reply.err != nil || reply.receipt != winner {
				t.Fatalf("winning request or its retries: %+v (%v)", reply.receipt, reply.err)
			}
		} else if reply.err != domain.Stale {
			t.Fatalf("different concurrent request: %+v (%v)", reply.receipt, reply.err)
		}
	}
	if count := workflowPlanCount(t, s, `SELECT count(*) FROM bean_v2_notes`); count != 1 {
		t.Fatalf("concurrent publication stored %d versions, want 1", count)
	}
}

func TestWorkflowNoteQBaseImportAndSourceIsolation(t *testing.T) {
	s := newWorkflowPlanStore(t)
	ctx := t.Context()
	bootstrap := domain.Hash([]byte("qbase store fixture main"))
	activeMain := WithMainCredential(ctx, bootstrap, bootstrap)

	body := []byte("# Month Rules\n\nUse Asia/Shanghai.\n")
	exp0 := 0
	imp := domain.WorkflowQBaseNoteImport{
		ProjectMarkdownSave: domain.ProjectMarkdownSave{Expected: &exp0, Digest: domain.Hash(body), Content: body},
		Source: domain.QBaseFileSource{
			Kind:         domain.QBaseFileSourceKind,
			VaultName:    "ledger-vault",
			RelPath:      "wiki/month-rules.md",
			SourceSHA256: domain.Hash(body),
		},
	}

	// Non-owner cannot import.
	if _, err := s.ImportWorkflowQBaseNote(activeMain, "main", workflowProject, "rules", imp); err != domain.Denied {
		t.Fatalf("main import err = %v, want domain.Denied", err)
	}
	if _, err := s.ImportWorkflowQBaseNote(ctx, "device:worker", workflowProject, "rules", imp); err != domain.Denied {
		t.Fatalf("device import err = %v, want domain.Denied", err)
	}

	// Owner imports v1; exact replay succeeds idempotently; differing source at same expected fails with Stale.
	v1, err := s.ImportWorkflowQBaseNote(ctx, "owner", workflowProject, "rules", imp)
	if err != nil || v1.Version != 1 || v1.Alias != "rules" || v1.Source.RelPath != "wiki/month-rules.md" {
		t.Fatalf("v1 import = (%+v, %v)", v1, err)
	}
	replay, err := s.ImportWorkflowQBaseNote(ctx, "owner", workflowProject, "rules", imp)
	if err != nil || replay.Version != 1 || replay.Digest != v1.Digest || replay.Source.RelPath != v1.Source.RelPath {
		t.Fatalf("exact replay = (%+v, %v)", replay, err)
	}
	diffSource := imp
	diffSource.Source.RelPath = "wiki/other-rules.md"
	if _, err := s.ImportWorkflowQBaseNote(ctx, "owner", workflowProject, "rules", diffSource); err != domain.Stale {
		t.Fatalf("different source replay err = %v, want domain.Stale", err)
	}
	// Plain PublishWorkflowNote replay must not collide with a qbase-imported version.
	if _, err := s.PublishWorkflowNote(ctx, "owner", workflowProject, "rules", imp.ProjectMarkdownSave); err != domain.Stale {
		t.Fatalf("plain publish replay against qbase version err = %v, want domain.Stale", err)
	}

	// Manual note without qbase source returns Missing on WorkflowNoteQBaseSource.
	manual := publishWorkflowNoteFixture(t, s, workflowProject, "manual", 0, "# Manual\n")
	if _, err := s.WorkflowNoteQBaseSource(ctx, "owner", workflowProject, manual.Alias, manual.Version); err != domain.Missing {
		t.Fatalf("manual note qbase source err = %v, want domain.Missing", err)
	}

	// Before approval: owner sees qbase source; main and device cannot see unshared version.
	gotOwner, err := s.WorkflowNoteQBaseSource(ctx, "owner", workflowProject, "rules", 1)
	if err != nil || gotOwner.Digest != v1.Digest || gotOwner.Source.RelPath != "wiki/month-rules.md" {
		t.Fatalf("owner qbase source = (%+v, %v)", gotOwner, err)
	}
	if _, err := s.WorkflowNoteQBaseSource(activeMain, "main", workflowProject, "rules", 1); err != domain.Denied {
		t.Fatalf("unshared main qbase source err = %v, want domain.Denied", err)
	}
	if _, err := s.WorkflowNoteQBaseSource(ctx, "device:worker", workflowProject, "rules", 1); err != domain.Denied {
		t.Fatalf("device qbase source err = %v, want domain.Denied", err)
	}

	// After owner approves a plan referencing v1, active main can read v1's qbase source.
	reading := domain.KnowledgeRead{Hash: v1.Digest, Text: string(body)}
	titleLayer, err := reading.Layer("title", domain.MaxKnowledgeBytes)
	if err != nil {
		t.Fatal(err)
	}
	summaryLayer, err := reading.Layer("summary", domain.MaxKnowledgeBytes)
	if err != nil {
		t.Fatal(err)
	}
	spec := workflowPlanFixture()
	spec.Issues[0].KnowledgeManifest = &domain.KnowledgeManifest{
		BudgetBytes: 512,
		Entries: []domain.KnowledgeEntry{{
			KnowledgeChoice: domain.KnowledgeChoice{ProjectMarkdownReceipt: v1.ProjectMarkdownReceipt, Reason: "Use qbase rules"},
			TitleHash:       titleLayer.LayerHash,
			SummaryHash:     summaryLayer.LayerHash,
		}},
	}
	plan := draftWorkflowPlanFixture(t, s, workflowProject, spec)
	approveWorkflowPlanFixture(t, s, plan)

	gotMain, err := s.WorkflowNoteQBaseSource(activeMain, "main", workflowProject, "rules", 1)
	if err != nil || gotMain.Digest != v1.Digest || gotMain.Source.RelPath != "wiki/month-rules.md" {
		t.Fatalf("approved main qbase source = (%+v, %v)", gotMain, err)
	}
	if _, err := s.WorkflowNoteQBaseSource(activeMain, "main", otherWorkflowProject, "rules", 1); err != domain.Denied {
		t.Fatalf("cross-project main qbase source err = %v, want domain.Denied", err)
	}
}
