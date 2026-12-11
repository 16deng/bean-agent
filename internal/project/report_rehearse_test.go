//go:build linux

package project

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestReportRehearsalRealGit(t *testing.T) {
	if _, err := os.Stat("/usr/bin/git"); os.IsNotExist(err) {
		t.Skip("system Git unavailable")
	}
	root, parent := t.TempDir(), t.TempDir()
	git := func(args ...string) []byte {
		t.Helper()
		out, err := gitWTRun(root, "", nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	git("init", "--template=")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.invalid")
	if err := os.Mkdir(filepath.Join(root, "reports"), 0700); err != nil {
		t.Fatal(err)
	}
	const old, final = "# Draft\nBody", "# Final\nBody"
	const patch = "diff --git a/reports/monthly.md b/reports/monthly.md\n--- a/reports/monthly.md\n+++ b/reports/monthly.md\n@@ -1,2 +1,2 @@\n-# Draft\n+# Final\n Body\n\\ No newline at end of file\n"
	write(MarkdownReport, old)
	git("add", "--", MarkdownReport)
	git("commit", "-m", "old")
	base := strings.TrimSpace(string(git("rev-parse", "HEAD")))
	write(MarkdownReport, "# Advanced\nAnother body\n")
	git("commit", "-am", "advance")
	head := strings.TrimSpace(string(git("rev-parse", "HEAD")))
	write(MarkdownReport, "# Staged\n")
	git("add", "--", MarkdownReport)
	write(MarkdownReport, "# Dirty\n")
	write("sentinel", "untracked")
	index, refs := read(".git/index"), git("show-ref")
	registrations := git("worktree", "list", "--porcelain")
	s := IssueExportSelection{Run: 1, Issue: 2, Revision: 3, Attempt: "attempt-1", SHA256: domain.Hash([]byte(final))}
	v := domain.Inspection{
		Delivery: domain.Delivery{Thread: domain.Thread, Run: s.Run, Issue: s.Issue, Revision: s.Revision, Attempt: s.Attempt,
			RunState: "succeeded", IssueState: "accepted", AcceptedBy: "main", WriteState: "written",
			ActualPath: domain.VersionFile(s.Run), InputHash: domain.Hash([]byte(old)), OutputHash: s.SHA256, AcceptedHash: s.SHA256},
		Spec:  domain.Spec{Path: MarkdownReport, Operation: domain.FirstLine, Output: domain.VersionPath, Title: "Final", Acceptor: "main"},
		Input: []byte(old), File: []byte(final),
	}
	gotPatch, err := ReportPatch(MarkdownReport, v.Input, v.File)
	if err != nil || string(gotPatch) != patch {
		t.Fatalf("patch = %q, %v", gotPatch, err)
	}
	unchanged := func() {
		t.Helper()
		entries, err := os.ReadDir(parent)
		if err != nil || len(entries) != 0 {
			t.Fatalf("private parent: %v, %v", entries, err)
		}
		if !bytes.Equal(index, read(".git/index")) || !bytes.Equal(refs, git("show-ref")) ||
			!bytes.Equal(registrations, git("worktree", "list", "--porcelain")) ||
			string(read(MarkdownReport)) != "# Dirty\n" || string(read("sentinel")) != "untracked" {
			t.Fatal("source changed")
		}
	}
	got, err := RehearseReport(root, base, parent, s, v)
	if err != nil || got.Verdict != "exact" || got.Cleanup != "removed" || got.Commit != base ||
		got.Replayed != domain.Hash([]byte(final)) || got.Patch != domain.Hash([]byte(patch)) {
		t.Fatalf("rehearsal: %+v, %v", got, err)
	}
	unchanged()
	if got, err = RehearseReport(root, head, parent, s, v); err == nil || got != (ReportRehearsal{}) {
		t.Fatalf("wrong base: %+v, %v", got, err)
	}
	unchanged()
	v.Spec.Title, v.File = "Draft", []byte(old)
	s.SHA256, v.OutputHash, v.AcceptedHash = v.InputHash, v.InputHash, v.InputHash
	got, err = RehearseReport(root, base, parent, s, v)
	if err != nil || got.Verdict != "exact_noop" || got.Replayed != v.InputHash || got.Patch != domain.Hash(nil) {
		t.Fatalf("no-op: %+v, %v", got, err)
	}
	unchanged()
}
