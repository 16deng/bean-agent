//go:build linux

package project

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

const MarkdownReport = "reports/monthly.md"

// ReportPatch generates one canonical hunk containing the entire unchanged body.
func ReportPatch(path string, before, after []byte) ([]byte, error) {
	old, body, ok := bytes.Cut(before, []byte{'\n'})
	title, unchanged, valid := bytes.Cut(after, []byte{'\n'})
	if path != MarkdownReport || len(before) > domain.MaxReport || len(after) > domain.MaxReport ||
		!ok || !valid || !utf8.Valid(before) || !utf8.Valid(after) ||
		bytes.IndexByte(before, 0) >= 0 || bytes.IndexByte(after, 0) >= 0 ||
		!bytes.HasPrefix(old, []byte("# ")) || !bytes.HasPrefix(title, []byte("# ")) || !bytes.Equal(body, unchanged) {
		return nil, domain.BadArtifact
	}
	if bytes.Equal(before, after) {
		return []byte{}, nil
	}
	n := 1 + bytes.Count(body, []byte{'\n'})
	if len(body) > 0 && body[len(body)-1] != '\n' {
		n++
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -1,%[2]d +1,%[2]d @@\n", path, n)
	fmt.Fprintf(&out, "-%s\n+%s\n", old, title)
	for len(body) > 0 {
		line, rest, terminated := bytes.Cut(body, []byte{'\n'})
		out.WriteByte(' ')
		out.Write(line)
		out.WriteByte('\n')
		if !terminated {
			out.WriteString("\\ No newline at end of file\n")
		}
		body = rest
	}
	return out.Bytes(), nil
}

type ReportRehearsal struct {
	Schema   string `json:"schema"`
	Thread   string `json:"thread_id"`
	Issue    int    `json:"issue_id"`
	Run      int    `json:"original_run_id"`
	Attempt  string `json:"attempt_id"`
	Revision int    `json:"revision"`
	Commit   string `json:"user_selected_base_commit"`
	Path     string `json:"path"`
	Input    string `json:"input_sha256"`
	Accepted string `json:"accepted_output_sha256"`
	Patch    string `json:"canonical_patch_sha256"`
	Replayed string `json:"replayed_output_sha256"`
	Verdict  string `json:"verdict"`
	Cleanup  string `json:"cleanup"`
}

// RehearseReport checks an inspection obtained through the authorized original
// delivery read. It does not authenticate an Inspection supplied by a caller.
func RehearseReport(root, commit, parent string, s IssueExportSelection, v domain.Inspection) (result ReportRehearsal, err error) {
	if err = s.Validate(); err != nil {
		return result, err
	}
	if v.Thread != domain.Thread || v.Run != s.Run || v.Issue != s.Issue || v.Revision != s.Revision {
		return result, domain.BadArtifact
	}
	if v.Attempt != s.Attempt {
		return result, domain.WrongAttempt
	}
	if v.RunState != "succeeded" || v.IssueState != "accepted" || v.AcceptedBy == "" || v.AcceptedBy != v.Spec.Acceptor {
		return result, domain.WrongState
	}
	if v.Spec.Operation != domain.FirstLine || v.Spec.Path != MarkdownReport || v.Spec.Output != domain.VersionPath || v.ActualPath != domain.VersionFile(s.Run) {
		return result, domain.BadArtifact
	}
	if v.WriteState != "written" || len(v.File) == 0 {
		return result, domain.Pending
	}
	if len(v.Input) == 0 || len(v.Input) > domain.MaxReport || len(v.File) > domain.MaxReport ||
		v.AcceptedHash != s.SHA256 || v.OutputHash != s.SHA256 || domain.Hash(v.File) != s.SHA256 || domain.Hash(v.Input) != v.InputHash {
		return result, domain.BadArtifact
	}
	if err = v.Spec.Validate(); err != nil {
		return result, err
	}
	want, err := domain.EditHeading(v.Input, v.Spec.Title)
	if err != nil || !bytes.Equal(want, v.File) {
		return result, domain.BadArtifact
	}
	patch, err := ReportPatch(MarkdownReport, v.Input, v.File)
	if err != nil {
		return result, err
	}
	if !filepath.IsAbs(root) || !filepath.IsAbs(parent) {
		return result, domain.Invalid
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return result, err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return result, err
	}
	if strings.Contains(parent, ":") {
		return result, domain.Invalid
	}
	checkout, err := prepareGitWorktree(root, commit, parent, &GitWorktreeFile{Path: MarkdownReport, SHA256: v.InputHash}, v.Input)
	if err != nil {
		return result, err
	}
	defer func() {
		common, cleanup := gitWTRun(root, "", nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if cleanup == nil {
			cleanup = removeGitWorktree(root, strings.TrimSuffix(string(common), "\n"), checkout)
		}
		if cleanup == nil {
			cleanup = os.Remove(filepath.Dir(checkout))
		}
		if cleanup != nil {
			result = ReportRehearsal{}
			err = errors.Join(err, fmt.Errorf("cleanup unconfirmed at %s: %w", filepath.Dir(checkout), cleanup))
		}
	}()

	if _, err = checkRehearsedReport(checkout, v.Input, v.InputHash); err != nil {
		return result, err
	}
	verdict := "exact_noop"
	if len(patch) != 0 {
		// Run outside Git repository discovery, but inside the private checkout.
		// -p2 strips a/reports/ and b/reports/ from the generated headers.
		// Unidiff-zero permits a heading-only file, whose hunk has no context.
		dir := filepath.Join(checkout, "reports")
		if _, err = gitWTRun(dir, checkout, patch, "apply", "--check", "--unidiff-zero", "--whitespace=nowarn", "-p2", "-"); err != nil {
			return result, err
		}
		if _, err = gitWTRun(dir, checkout, patch, "apply", "--unidiff-zero", "--whitespace=nowarn", "-p2", "-"); err != nil {
			return result, err
		}
		verdict = "exact"
	}
	got, err := checkRehearsedReport(checkout, v.File, s.SHA256)
	if err != nil {
		return result, err
	}
	return ReportRehearsal{
		Schema: "bean.report-rehearsal.v1", Thread: v.Thread, Issue: s.Issue, Run: s.Run,
		Attempt: s.Attempt, Revision: s.Revision, Commit: commit, Path: MarkdownReport,
		Input: v.InputHash, Accepted: s.SHA256, Patch: domain.Hash(patch), Replayed: got,
		Verdict: verdict, Cleanup: "removed",
	}, nil
}

func checkRehearsedReport(checkout string, expected []byte, digest string) (string, error) {
	h, err := Open(checkout)
	if err != nil {
		return "", err
	}
	defer h.Close()
	dir, name, err := h.parent(MarkdownReport, false)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	// Reuse the export's no-follow, regular-file, bounded exact comparison.
	f, _, err := compareIssueExport(int(dir.Fd()), name, expected)
	if err != nil {
		return "", err
	}
	if err = f.Close(); err != nil {
		return "", err
	}
	// The comparison above proves the read bytes equal expected.
	got := domain.Hash(expected)
	if got != digest {
		return "", domain.BadArtifact
	}
	return got, nil
}
