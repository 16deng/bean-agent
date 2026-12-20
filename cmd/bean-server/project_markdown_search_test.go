//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func TestProjectMarkdownSearchVisibility(t *testing.T) {
	f := codingProject(t)
	const shared = "# 旧规则\r\n部署指南：100%_ready\r\n"
	const private = "# 新规则\n后续步骤由 owner 私下确认。"
	one := saveMemory(t, f, "guide", 0, shared)
	twin := saveMemory(t, f, "parallel", 0, shared)
	draft := f.call(f.owner, "", "draft-code", "main", "--knowledge-version", one.Alias, "1", one.Digest)
	two := saveMemory(t, f, one.Alias, 1, shared)
	three := saveMemory(t, f, one.Alias, two.Version, private)

	search := func(f *fixture, token string, query domain.ProjectMarkdownSearch, want ...domain.ProjectMarkdownReceipt) {
		t.Helper()
		c := client.Client{Addr: f.addr, Token: token}
		page, err := c.SearchProjectMarkdown(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		if page.Entries == nil || len(page.Entries) != len(want) || page.NextAfter != "" ||
			(len(want) > 0 && !reflect.DeepEqual(page.Entries, want)) {
			t.Fatalf("result did not match visible exact versions: %+v", page)
		}
	}
	oldQuery := domain.ProjectMarkdownSearch{Query: "部署指南：100%_ready"}
	search(f, f.main, oldQuery)
	f.call(f.owner, "", "approve", "1", draft["sha256"].(string))
	search(f, f.owner, oldQuery, twin)
	search(f, f.main, oldQuery, one)
	search(f, f.owner, domain.ProjectMarkdownSearch{Query: "后续步骤"}, three)
	search(f, f.main, domain.ProjectMarkdownSearch{Query: "后续步骤"})
	f.call(f.main, "", "draft-code", "main", "--knowledge-version", one.Alias, "1", one.Digest)
	search(f, f.main, domain.ProjectMarkdownSearch{}, one)

	other := codingProject(t)
	saveMemory(t, other, "guide", 0, "# Another project's guide")
	search(other, other.owner, oldQuery)
	search(other, other.main, domain.ProjectMarkdownSearch{})

	ctx := t.Context()
	db, err := postgres.Open(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	foreign, err := project.Open(other.root)
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	if _, err := db.SearchProjectMarkdown(ctx, "owner", foreign, oldQuery); !errors.Is(err, domain.Denied) {
		t.Fatal("mismatched project binding was not refused", err)
	}
	worker := client.Client{Addr: f.addr, Token: f.worker}
	if _, err := worker.SearchProjectMarkdown(ctx, oldQuery); !errors.Is(err, domain.Denied) {
		t.Fatal("worker could search the project library", err)
	}
	owner := client.Client{Addr: f.addr, Token: f.owner}
	for _, suffix := range []string{"?query=x&query=y", "?query=%00", "?after=INVALID", "?other=x", "?query=" + strings.Repeat("x", 257)} {
		if _, err := owner.Call(ctx, "GET", "/v1/threads/ledger/project-markdown"+suffix, nil); !errors.Is(err, domain.Invalid) {
			t.Fatalf("malformed search %q was not refused: %v", suffix, err)
		}
	}

	f.stop()
	f.start()
	value := f.call(f.main, "", "knowledge", "search", oldQuery.Query)
	raw, err := json.Marshal(value)
	var page domain.ProjectMarkdownIndex
	if err != nil || json.Unmarshal(raw, &page) != nil || !reflect.DeepEqual(page.Entries, []domain.ProjectMarkdownReceipt{one}) {
		t.Fatal("CLI lost the shared version after restart", value, err)
	}
	const frame = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"bean_knowledge_search","arguments":{"query":"部署指南"}}}`
	reply := runMCP(t, f.addr, f.main, mcpInitialize, frame)[1]
	if bytes.Contains(reply.Result, []byte("部署指南")) || bytes.Contains(reply.Result, []byte("parallel")) {
		t.Fatalf("MCP returned content or an unshared alias: %s", reply.Result)
	}
	wire, err := json.Marshal(reply.check(t, ""))
	if err != nil || json.Unmarshal(wire, &page) != nil || !reflect.DeepEqual(page.Entries, []domain.ProjectMarkdownReceipt{one}) {
		t.Fatal("MCP did not return the exact shared selector", string(wire), err)
	}
	runMCP(t, f.addr, f.worker, mcpInitialize, frame)[1].check(t, string(domain.Denied))

	newMain := rand.Text() + rand.Text()
	owner.Addr = f.addr
	handoff := domain.MainHandoff{ExpectedEpoch: 1, Name: "search-main", Digest: domain.Hash([]byte(newMain))}
	if _, err := owner.Call(ctx, "POST", "/v1/threads/ledger/main", handoff); err != nil {
		t.Fatal(err)
	}
	oldMain := client.Client{Addr: f.addr, Token: f.main}
	if _, err := oldMain.SearchProjectMarkdown(ctx, oldQuery); !errors.Is(err, domain.Fault("unauthenticated")) {
		t.Fatal("replaced main could still search", err)
	}
	currentRoot, err := project.Open(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer currentRoot.Close()
	// Reproduce a request that authenticated before the handoff but starts
	// its search transaction after the handoff has committed.
	oldDigest := domain.Hash([]byte(f.main))
	staleRequest := postgres.WithMainCredential(ctx, oldDigest, oldDigest)
	if _, err := db.SearchProjectMarkdown(staleRequest, "main", currentRoot, oldQuery); !errors.Is(err, domain.Denied) {
		t.Fatal("search did not recheck the already authenticated main", err)
	}
	search(f, newMain, oldQuery, one)
}

func TestProjectMarkdownSearchPages(t *testing.T) {
	f := titleProject(t)
	latest := make([]domain.ProjectMarkdownReceipt, 0, domain.ProjectMarkdownPageSize+1)
	for i := 0; i <= domain.ProjectMarkdownPageSize; i++ {
		// The archive may contain U+0000 because it stores original UTF-8 bytes.
		latest = append(latest, saveMemory(t, f, fmt.Sprintf("guide-%02d", i), 0, "# Notes\x00index-marker\n"))
	}
	search := func(after string) domain.ProjectMarkdownIndex {
		t.Helper()
		args := []string{"knowledge", "search", "index-marker"}
		if after != "" {
			args = append(args, after)
		}
		v := f.call(f.owner, "", args...)
		b, err := json.Marshal(v)
		var page domain.ProjectMarkdownIndex
		if err != nil || json.Unmarshal(b, &page) != nil {
			t.Fatal("invalid CLI search page", err)
		}
		return page
	}
	first := search("")
	if !reflect.DeepEqual(first.Entries, latest[:domain.ProjectMarkdownPageSize]) ||
		first.NextAfter != latest[domain.ProjectMarkdownPageSize-1].Alias {
		t.Fatal("bad first page", first)
	}
	last := search(first.NextAfter)
	if !reflect.DeepEqual(last.Entries, latest[domain.ProjectMarkdownPageSize:]) || last.NextAfter != "" {
		t.Fatal("bad tail page", last)
	}
	end := search(last.Entries[0].Alias)
	if end.Entries == nil || len(end.Entries) != 0 || end.NextAfter != "" {
		t.Fatal("bad empty page", end)
	}
}
