//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func TestProjectMarkdownTransfer(t *testing.T) {
	source, target := titleProject(t), titleProject(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cli := func(f *fixture, input []byte, args ...string) ([]byte, string, error) {
		cmd := exec.CommandContext(ctx, program, append([]string{"knowledge"}, args...)...)
		cmd.Dir = f.root
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + f.owner}
		cmd.Stdin = bytes.NewReader(input)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		return out, stderr.String(), err
	}
	ok := func(f *fixture, input []byte, args ...string) []byte {
		t.Helper()
		out, stderr, err := cli(f, input, args...)
		if err != nil {
			t.Fatalf("knowledge %s: %v %s", args[0], err, stderr)
		}
		return out
	}
	checkDenied := func(label string, got, want error) {
		t.Helper()
		if !errors.Is(got, want) {
			t.Fatalf("%s: got %v, want %v", label, got, want)
		}
	}
	makeClient := func(f *fixture, token string) client.Client { return client.Client{Addr: f.addr, Token: token} }
	srcOwner, dstOwner := makeClient(source, source.owner), makeClient(target, target.owner)
	dstMain := makeClient(target, target.main)
	const prefix = "# Private heading\r\n\r\n"
	excerpt := []byte("# 月末规则\r\n\r\nCafe\u0301: leave cents intact.")
	full := []byte(prefix + string(excerpt) + "\r\n\r\nPrivate suffix")
	var sourceNote domain.ProjectMarkdownReceipt
	if err := json.Unmarshal(ok(source, full, "save", "bounds", "0"), &sourceNote); err != nil || sourceNote.Digest != domain.Hash(full) {
		t.Fatal("unexpected source receipt", sourceNote, err)
	}
	span := domain.ProjectMarkdownSpan{Start: len(prefix), End: len(prefix) + len(excerpt)}
	exportArgs := []string{"export", sourceNote.Alias, "1", sourceNote.Digest, strconv.Itoa(span.Start), strconv.Itoa(span.End)}
	encoded := ok(source, nil, exportArgs...)
	var bundle domain.ProjectMarkdownExport
	if err := json.Unmarshal(encoded, &bundle); err != nil || !bundle.Matches(sourceNote, &span) || !bytes.Equal(bundle.Content, excerpt) {
		t.Fatalf("exported incorrect excerpt: %v", err)
	}
	whole, err := srcOwner.ExportProjectMarkdown(ctx, sourceNote, nil)
	if err != nil || !bytes.Equal(whole.Content, full) || whole.Origin.ProjectID != bundle.Origin.ProjectID || whole.Digest == bundle.Digest {
		t.Fatal("whole export must preserve the source and differ from the excerpt", err)
	}
	for _, token := range []string{source.main, source.worker} {
		_, err := makeClient(source, token).ExportProjectMarkdown(ctx, sourceNote, &span)
		checkDenied("non-owner export", err, domain.Denied)
	}
	for _, badSpan := range []domain.ProjectMarkdownSpan{
		{Start: span.Start + 3, End: span.End}, // Starts in the first non-ASCII rune.
		{Start: len(prefix) - 2, End: len(prefix)},
		{Start: span.Start, End: len(full) + 1},
	} {
		_, err := srcOwner.ExportProjectMarkdown(ctx, sourceNote, &badSpan)
		checkDenied("invalid byte range", err, domain.Invalid)
	}
	zero := 0
	importReq := domain.ProjectMarkdownImport{Expected: &zero, Export: bundle}
	for _, token := range []string{target.main, target.worker} {
		_, err := makeClient(target, token).ImportProjectMarkdown(ctx, "imported", importReq)
		checkDenied("non-owner import", err, domain.Denied)
	}
	_, err = srcOwner.ImportProjectMarkdown(ctx, "imported", importReq)
	checkDenied("same project import", err, domain.Denied)
	if out, stderr, err := cli(target, encoded, "import", "imported", "0", whole.Digest); err == nil || len(out) != 0 || !strings.Contains(stderr, "matching EXPORT_SHA256") {
		t.Fatalf("mismatched export digest was not refused locally: %v %s", err, stderr)
	}
	corrupt := importReq
	corrupt.Export.Origin.Note.Version++
	_, err = dstOwner.Call(ctx, http.MethodPost, "/v1/threads/ledger/project-markdown/imported/import", corrupt)
	checkDenied("modified origin via HTTP", err, domain.Invalid)
	_, err = dstOwner.ProjectMarkdownImportOrigin(ctx, sourceNote)
	checkDenied("foreign version lookup", err, domain.Missing)

	// Race two origins with identical selected bytes at the same destination version.
	var duplicateNote domain.ProjectMarkdownReceipt
	if err := json.Unmarshal(ok(source, excerpt, "save", "duplicate", "0"), &duplicateNote); err != nil {
		t.Fatal(err)
	}
	duplicate, err := srcOwner.ExportProjectMarkdown(ctx, duplicateNote, nil)
	if err != nil || duplicate.Digest == bundle.Digest || !bytes.Equal(duplicate.Content, bundle.Content) {
		t.Fatal("expected identical transfer bytes from distinct origins", err)
	}
	duplicateReq := domain.ProjectMarkdownImport{Expected: &zero, Export: duplicate}
	type attempt struct {
		receipt domain.ImportedProjectMarkdown
		export  string
		err     error
	}
	start, attempts := make(chan struct{}), make(chan attempt, 2)
	for _, req := range []domain.ProjectMarkdownImport{importReq, duplicateReq} {
		go func() {
			<-start
			saved, err := dstOwner.ImportProjectMarkdown(ctx, "raced", req)
			attempts <- attempt{saved, req.Export.Digest, err}
		}()
	}
	close(start)
	one, two := <-attempts, <-attempts
	if one.err != nil {
		one, two = two, one
	}
	if one.err != nil || one.receipt.Version != 1 || !errors.Is(two.err, domain.Stale) {
		t.Fatalf("expected one import and one stale attempt, got %v %v", one.err, two.err)
	}
	if got, err := dstOwner.ProjectMarkdownImportOrigin(ctx, one.receipt.ProjectMarkdownReceipt); err != nil || got != one.receipt || got.ExportDigest != one.export {
		t.Fatal("destination origin could not identify the winning export", err)
	}

	want := domain.ImportedProjectMarkdown{
		ProjectMarkdownReceipt: domain.ProjectMarkdownReceipt{Alias: "imported", Version: 1, Digest: domain.Hash(excerpt)},
		Origin:                 bundle.Origin, ExportDigest: bundle.Digest,
	}
	checkReceipt := func(raw []byte) {
		t.Helper()
		var got domain.ImportedProjectMarkdown
		if err := json.Unmarshal(raw, &got); err != nil || got != want || got.Validate() != nil {
			t.Fatalf("unexpected import receipt: %v %v", got, err)
		}
	}
	checkReceipt(ok(target, encoded, "import", "imported", "0", bundle.Digest))
	_, err = dstMain.ProjectMarkdownImportOrigin(ctx, want.ProjectMarkdownReceipt)
	checkDenied("unshared import", err, domain.Denied)
	draft := target.call(target.owner, "", "draft-code", "main", "--knowledge-version", "imported", "1", want.Digest)
	target.call(target.owner, "", "approve", "1", draft["sha256"].(string))
	visible, err := dstMain.ProjectMarkdownImportOrigin(ctx, want.ProjectMarkdownReceipt)
	if err != nil || visible != want {
		t.Fatal("approved exact import origin not available to main", err)
	}
	// A different alias with the same bytes is private until separately approved.
	_, err = dstMain.ProjectMarkdownImportOrigin(ctx, one.receipt.ProjectMarkdownReceipt)
	checkDenied("unshared same-byte alias", err, domain.Denied)
	pair := target.call(target.owner, "", "draft-code", "main", "--knowledge-pair", "1024",
		"imported", "1", want.Digest, "Primary guidance", "raced", "1", want.Digest, "Independent copy")
	_, err = dstMain.ProjectMarkdownImportOrigin(ctx, one.receipt.ProjectMarkdownReceipt)
	checkDenied("unapproved pair", err, domain.Denied)
	target.call(target.owner, "", "approve", "2", pair["sha256"].(string))
	if got, err := dstMain.ProjectMarkdownImportOrigin(ctx, one.receipt.ProjectMarkdownReceipt); err != nil || got != one.receipt {
		t.Fatal("approved pair did not share the second exact import origin", err)
	}
	if got, err := dstMain.SearchProjectMarkdown(ctx, domain.ProjectMarkdownSearch{Query: "raced"}); err != nil || len(got.Entries) != 0 {
		t.Fatal("pair approval changed single-note search visibility", err)
	}
	_, err = dstMain.Call(ctx, http.MethodPost, "/v1/threads/ledger/project-markdown/raced/1/"+want.Digest+"/draft", map[string]string{"acceptor": "main"})
	checkDenied("pair-only note in a main single-note draft", err, domain.Denied)
	_, err = makeClient(target, target.worker).ProjectMarkdownImportOrigin(ctx, want.ProjectMarkdownReceipt)
	checkDenied("worker import origin", err, domain.Denied)
	ok(source, []byte("# New private version"), "save", "bounds", "1")
	source.stop()
	target.stop()
	target.start()
	checkReceipt(ok(target, nil, "origin", "imported", "1", want.Digest))
	if got := ok(target, nil, "read", "imported", "1", want.Digest); !bytes.Equal(got, excerpt) {
		t.Fatal("destination bytes changed after source update and restart")
	}
	ok(target, excerpt, "save", "imported", "1")
	dstOwner = makeClient(target, target.owner)
	_, err = dstOwner.ProjectMarkdownImportOrigin(ctx, domain.ProjectMarkdownReceipt{Alias: "imported", Version: 2, Digest: want.Digest})
	checkDenied("same bytes in a later ordinary save", err, domain.Missing)

	// A failure writing the origin rolls the new Markdown version back as well.
	store, err := postgres.Open(ctx, target.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.Pool.Exec(ctx, `ALTER TABLE bean_project_markdown_imports ADD CHECK (alias <> 'rejected')`); err != nil {
		t.Fatal(err)
	}
	host, err := project.Open(target.root)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	newMain := rand.Text() + rand.Text()
	if _, err := dstOwner.Call(ctx, http.MethodPost, "/v1/threads/ledger/main", domain.MainHandoff{
		ExpectedEpoch: 1, Name: "import-main", Digest: domain.Hash([]byte(newMain)),
	}); err != nil {
		t.Fatal(err)
	}
	oldDigest := domain.Hash([]byte(target.main))
	_, err = store.ProjectMarkdownImportOrigin(postgres.WithMainCredential(ctx, oldDigest, oldDigest), "main", host, want.ProjectMarkdownReceipt)
	checkDenied("old authenticated main after handoff", err, domain.Denied)
	if got, err := makeClient(target, newMain).ProjectMarkdownImportOrigin(ctx, want.ProjectMarkdownReceipt); err != nil || got != want {
		t.Fatal("current main could not read the exact import origin", err)
	}
	if _, err := store.ImportProjectMarkdown(ctx, "owner", host, "rejected", importReq); err == nil {
		t.Fatal("forced origin write failure returned success")
	}
	history, err := store.ProjectMarkdownHistory(ctx, "owner", host, "rejected", 0)
	if err != nil || len(history.Versions) != 0 {
		t.Fatalf("failed import left a Markdown version: %v %v", history, err)
	}
	foreignHost, err := project.Open(source.root)
	if err != nil {
		t.Fatal(err)
	}
	defer foreignHost.Close()
	_, err = store.ImportProjectMarkdown(ctx, "owner", foreignHost, "different", importReq)
	checkDenied("target store with foreign project binding", err, domain.Denied)
	t.Logf("source %s v%d, exported %d bytes, destination %s/v%d SHA %s and export SHA %s", sourceNote.Alias, sourceNote.Version, len(excerpt), want.Alias, want.Version, want.Digest, want.ExportDigest)
}
