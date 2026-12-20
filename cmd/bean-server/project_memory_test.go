//go:build linux || darwin

package main

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func saveMemory(t *testing.T, f *fixture, alias string, expected int, body string) domain.ProjectMarkdownReceipt {
	t.Helper()
	c := client.Client{Addr: f.addr, Token: f.owner}
	req := domain.ProjectMarkdownSave{Expected: &expected, Digest: domain.Hash([]byte(body)), Content: []byte(body)}
	var saved domain.ProjectMarkdownReceipt
	if err := c.Value(t.Context(), "POST", "/v1/threads/ledger/project-markdown/"+alias, req, &saved); err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestProjectMemoryContext(t *testing.T) {
	f := codingProject(t)
	const old = "# 规则\r\n\r\n月初计入。\r\n"
	const next = "# 规则\n\n第二版"
	one := saveMemory(t, f, "march", 0, old)
	twin := saveMemory(t, f, "private", 0, old)
	draft := func(token, fault string, src domain.ProjectMarkdownReceipt) domain.Plan {
		t.Helper()
		v := f.call(token, fault, "draft-code", "main", "--knowledge-version", src.Alias, strconv.Itoa(src.Version), src.Digest, "--review-owner")
		var p domain.Plan
		b, err := json.Marshal(v)
		if err != nil || json.Unmarshal(b, &p) != nil {
			t.Fatal("invalid plan", err)
		}
		if fault == "" && (p.KnowledgeSource == nil || *p.KnowledgeSource != src || p.Spec.Reviewer != "owner" ||
			p.ApprovedBy != nil || p.Active || p.Digest != p.Spec.Digest() || domain.Hash([]byte(p.KnowledgeText)) != src.Digest) {
			t.Fatal("draft did not pin the selected source")
		}
		return p
	}
	draft(f.main, "scope_denied", one)
	draft(f.worker, "scope_denied", one)
	p := draft(f.owner, "", one)
	f.call(f.main, "plan_not_approved", "delegate", "1", p.Digest)
	draft(f.main, "scope_denied", one)
	f.call(f.owner, "", "approve", "1", p.Digest)
	f.call(f.main, "", "delegate", "1", p.Digest)
	w := client.Client{Addr: f.addr, Token: f.worker}
	var work domain.Work
	if err := w.Value(t.Context(), "POST", "/v1/runs/1/claim", nil, &work); err != nil || work.KnowledgeSource == nil || *work.KnowledgeSource != one {
		t.Fatal("wrong source in attempt manifest", err)
	}
	if manifest, err := w.CodingInputManifest(t.Context(), 1, work.Attempt); err != nil || manifest.Files[0].SHA256 != work.InputHash {
		t.Fatal("reviewed run lost its approved source manifest", err)
	}
	if _, err := w.Call(t.Context(), "POST", "/v1/runs/1/start", map[string]string{"sha256": work.InputHash}); err != nil {
		t.Fatal(err)
	}
	two := saveMemory(t, f, "march", 1, next)
	draft(f.main, "scope_denied", twin)
	draft(f.main, "scope_denied", two)
	mismatch := one
	mismatch.Digest = two.Digest
	draft(f.owner, "not_found", mismatch)
	if reused := draft(f.main, "", one); reused.Revision != 2 {
		t.Fatal("rejected selections changed the revision counter")
	}
	p3 := draft(f.owner, "", two)
	f.stop()
	f.start()
	w.Addr = f.addr
	if note, err := w.Knowledge(t.Context(), 1, work.Attempt, one.Digest); err != nil || note.Text != old {
		t.Fatal("old running attempt lost its frozen context after restart", err)
	}
	if _, err := w.Knowledge(t.Context(), 1, work.Attempt, two.Digest); !errors.Is(err, domain.Missing) {
		t.Fatal("old attempt read a new version", err)
	}
	f.call(f.owner, "", "approve", "3", p3.Digest)
	f.call(f.main, "", "delegate", "3", p3.Digest)
	var w2 domain.Work
	if err := w.Value(t.Context(), "POST", "/v1/runs/2/claim", nil, &w2); err != nil || w2.KnowledgeSource == nil || *w2.KnowledgeSource != two {
		t.Fatal("second run did not select v2", err)
	}
	if _, err := w.Call(t.Context(), "POST", "/v1/runs/2/start", map[string]string{"sha256": w2.InputHash}); err != nil {
		t.Fatal(err)
	}
	if note, err := w.Knowledge(t.Context(), 2, w2.Attempt, two.Digest); err != nil || note.Text != next {
		t.Fatal("second run did not receive v2", err)
	}
	if _, err := w.Knowledge(t.Context(), 1, work.Attempt, one.Digest); !errors.Is(err, domain.Missing) {
		t.Fatal("superseded attempt still has a live grant", err)
	}
	historical := f.call(f.main, "", "show", "1")
	if historical["knowledge_text"] != old || historical["knowledge_source"].(map[string]any)["alias"] != one.Alias {
		t.Fatal("historical pin lost")
	}
}

func TestProjectMemoryHistory(t *testing.T) {
	f := codingProject(t)
	const alias = "guide"
	for v := 0; v <= domain.ProjectMarkdownPageSize; v++ {
		saveMemory(t, f, alias, v, "version "+strconv.Itoa(v+1))
	}
	var page domain.ProjectMarkdownHistory
	read := func(args ...string) {
		t.Helper()
		v := f.call(f.owner, "", append([]string{"knowledge", "history", alias}, args...)...)
		b, err := json.Marshal(v)
		page = domain.ProjectMarkdownHistory{}
		if err != nil || json.Unmarshal(b, &page) != nil {
			t.Fatal(err)
		}
	}
	read()
	if len(page.Versions) != domain.ProjectMarkdownPageSize || page.NextBefore != 2 || page.Versions[0].Version != domain.ProjectMarkdownPageSize+1 {
		t.Fatal("unexpected first page", page)
	}
	saveMemory(t, f, alias, domain.ProjectMarkdownPageSize+1, "concurrent update")
	read(strconv.Itoa(page.NextBefore))
	if len(page.Versions) != 1 || page.Versions[0].Version != 1 || page.NextBefore != 0 {
		t.Fatal("older page changed after append", page)
	}
	read("1")
	if page.Versions == nil || len(page.Versions) != 0 || page.NextBefore != 0 {
		t.Fatal("expected an empty page", page)
	}
	for _, token := range []string{f.worker, f.main} {
		c := client.Client{Addr: f.addr, Token: token}
		if _, err := c.Call(t.Context(), "GET", "/v1/threads/ledger/project-markdown/guide/history", nil); !errors.Is(err, domain.Denied) {
			t.Fatal("private history returned", err)
		}
	}
	other := codingProject(t)
	history := other.call(other.owner, "", "knowledge", "history", alias)
	if len(history["versions"].([]any)) != 0 {
		t.Fatal("history from another project")
	}
	other.call(other.owner, "not_found", "draft-code", "owner", "--knowledge-version", alias, "1", domain.Hash([]byte("version 1")))
}
