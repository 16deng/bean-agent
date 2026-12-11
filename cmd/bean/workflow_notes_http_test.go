package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestRD02WorkflowNotesHTTP(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	owner := client.Client{Addr: f.addr, Token: f.owner}
	main := client.Client{Addr: f.addr, Token: f.main}
	const projectID, otherID = "proj_knowledge", "proj_other_knowledge"
	head := strings.Repeat("a", 40)
	for _, id := range []string{projectID, otherID} {
		_, err := owner.RegisterProject(ctx, domain.ProjectRegistration{ProjectID: id, Name: id, InitialCommit: head})
		if err != nil {
			t.Fatal(err)
		}
	}
	const alias = "guide"
	initial, previous := 0, 1
	first := []byte("# Fixture guide\n\nApproved reference paragraph.\n\nMore detail.\n")
	second := []byte("# Fixture guide\n\nA separate private revision.\n")
	firstSave := domain.ProjectMarkdownSave{Expected: &initial, Digest: domain.Hash(first), Content: first}
	secondSave := domain.ProjectMarkdownSave{Expected: &previous, Digest: domain.Hash(second), Content: second}
	if _, err := main.PublishWorkflowNote(ctx, projectID, alias, firstSave); !errors.Is(err, domain.Denied) {
		t.Fatalf("main publication permission: %v", err)
	}
	old, err := owner.PublishWorkflowNote(ctx, projectID, alias, firstSave)
	if err != nil || old.Version != 1 || old.Alias != alias || old.Digest != firstSave.Digest {
		t.Fatalf("unexpected publish receipt: %+v (%v)", old, err)
	}
	if _, err := owner.PublishWorkflowNote(ctx, otherID, alias, firstSave); err != nil {
		t.Fatal(err)
	}
	checkIndex := func(c client.Client, project string, q domain.ProjectMarkdownSearch, want ...domain.ProjectMarkdownReceipt) {
		t.Helper()
		index, err := c.SearchWorkflowNotes(ctx, project, q)
		if err != nil || len(index.Entries) != len(want) || index.NextAfter != "" {
			t.Fatalf("project %s index %+v, want %+v (%v)", project, index, want, err)
		}
		for i := range want {
			if index.Entries[i] != want[i] {
				t.Fatalf("project %s entry %+v, want %+v", project, index.Entries[i], want[i])
			}
		}
	}
	checkIndex(main, projectID, domain.ProjectMarkdownSearch{})
	reading := domain.KnowledgeRead{Hash: old.Digest, Text: string(first)}
	title, err := reading.Layer("title", domain.MaxKnowledgeBytes)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := reading.Layer("summary", domain.MaxKnowledgeBytes)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := main.DraftWorkflowPlan(ctx, projectID, domain.WorkflowPlanSpec{
		Goal: "Use the approved guide", BaseCommit: head, Acceptor: "owner",
		Issues: []domain.WorkflowIssueSpec{{IssueKey: "prepare", Title: "Prepare", Role: "developer",
			KnowledgeManifest: &domain.KnowledgeManifest{BudgetBytes: 256, Entries: []domain.KnowledgeEntry{{
				KnowledgeChoice: domain.KnowledgeChoice{ProjectMarkdownReceipt: old, Reason: "Project guide"},
				TitleHash:       title.LayerHash, SummaryHash: summary.LayerHash,
			}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkIndex(main, projectID, domain.ProjectMarkdownSearch{})
	if _, err := owner.ApproveWorkflowPlan(ctx, projectID, draft.Revision, draft.Digest); err != nil {
		t.Fatal(err)
	}
	current, err := owner.PublishWorkflowNote(ctx, projectID, alias, secondSave)
	if err != nil || current.Version != 2 || current.Digest != secondSave.Digest {
		t.Fatalf("unexpected second receipt: %+v (%v)", current, err)
	}
	checkIndex(owner, projectID, domain.ProjectMarkdownSearch{}, current)
	checkIndex(main, projectID, domain.ProjectMarkdownSearch{Query: alias}, old)
	checkIndex(main, projectID, domain.ProjectMarkdownSearch{Query: "private revision"})
	checkIndex(main, otherID, domain.ProjectMarkdownSearch{})
	if _, err := main.WorkflowNote(ctx, projectID, alias, old.Version); !errors.Is(err, domain.Denied) {
		t.Fatalf("main could fetch an original note: %v", err)
	}
	read, err := owner.WorkflowNote(ctx, projectID, alias, old.Version)
	if err != nil || read.ProjectMarkdownReceipt != old || !bytes.Equal(read.Content, first) {
		t.Fatalf("owner exact version read: %+v (%v)", read.ProjectMarkdownReceipt, err)
	}
}
