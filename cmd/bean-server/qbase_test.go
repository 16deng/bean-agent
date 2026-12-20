//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/qbase"
)

func buildBeanBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bean")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build bean binary: %v\n%s", err, out)
	}
	return bin
}

func runBeanNoCreds(bin string, args ...string) (stdout, stderr string, err error) {
	cmd := exec.Command(bin, args...)
	// Explicitly clear control-plane env vars to verify zero network/token dependency.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

func TestQBaseInspectCLI(t *testing.T) {
	bin := buildBeanBinary(t)

	vault := t.TempDir()
	for _, d := range []string{".qbase", "raw/samples", "wiki", "works", "daily", "inbox", "assets/blobs", "projects/ledger"} {
		if err := os.MkdirAll(filepath.Join(vault, d), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(vault, ".qbase/config.yaml"), []byte("protocol: qbase/v0\nname: demo-vault\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ruleBytes := []byte("# Billing Rules\n\nUTC+8 month boundaries.\n")
	if err := os.WriteFile(filepath.Join(vault, "wiki/rule.md"), ruleBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vault, "works/essay.md"), []byte("human only\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// Normal path: qbase/v0 vault + output dir + source dir + source file.
	stdout, stderr, err := runBeanNoCreds(bin,
		"qbase", "inspect",
		"--vault", vault,
		"--project-dir", "projects/ledger",
		"--source-dir", "wiki",
		"--source", "wiki/rule.md",
	)
	if err != nil {
		t.Fatalf("bean qbase inspect failed: %v\nstderr=%s", err, stderr)
	}
	if strings.Contains(stdout, vault) {
		t.Fatalf("inspect stdout leaked absolute host vault path: %s", stdout)
	}
	var report qbase.Inspection
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("invalid JSON stdout: %v\n%s", err, stdout)
	}
	if report.Protocol != qbase.ProtocolV0 || report.VaultName != "demo-vault" ||
		report.ProjectDir != "projects/ledger" || report.OutputDir != "projects/ledger/bean" ||
		report.OutputExists || report.SourceDir != "wiki" || report.Source == nil {
		t.Fatalf("unexpected CLI report: %+v", report)
	}
	if report.Source.RelPath != "wiki/rule.md" ||
		report.Source.SizeBytes != len(ruleBytes) ||
		report.Source.SHA256 != domain.Hash(ruleBytes) ||
		!report.Source.ValidUTF8 || !report.Source.WithinNoteLimit {
		t.Fatalf("unexpected CLI source metadata: %+v", report.Source)
	}
	// Verify read-only: projects/ledger/bean must not be created.
	if _, err := os.Lstat(filepath.Join(vault, "projects/ledger/bean")); !os.IsNotExist(err) {
		t.Fatalf("inspect modified vault filesystem: %v", err)
	}

	// Plain compatible directory (without .qbase/) and relative --vault path.
	plainParent := t.TempDir()
	plainVault := filepath.Join(plainParent, "plain-vault")
	if err := os.MkdirAll(filepath.Join(plainVault, "raw"), 0700); err != nil {
		t.Fatal(err)
	}
	plainFile := []byte("# Plain Note\n")
	if err := os.WriteFile(filepath.Join(plainVault, "raw/note.md"), plainFile, 0600); err != nil {
		t.Fatal(err)
	}
	relCmd := exec.Command(bin,
		"qbase", "inspect",
		"--vault", "./plain-vault",
		"--project-dir", "projects/ledger",
		"--source", "raw/note.md",
	)
	relCmd.Dir = plainParent
	relCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	var relOut, relErr bytes.Buffer
	relCmd.Stdout = &relOut
	relCmd.Stderr = &relErr
	if err := relCmd.Run(); err != nil {
		t.Fatalf("relative plain vault inspect failed: %v\nstderr=%s", err, relErr.String())
	}
	if strings.Contains(relOut.String(), plainParent) {
		t.Fatalf("relative inspect stdout leaked host path: %s", relOut.String())
	}
	var plainReport qbase.Inspection
	if err := json.Unmarshal(relOut.Bytes(), &plainReport); err != nil {
		t.Fatalf("invalid plain JSON stdout: %v\n%s", err, relOut.String())
	}
	if plainReport.Protocol != qbase.ProtocolPlain || plainReport.VaultName != "" ||
		plainReport.Source == nil || plainReport.Source.SHA256 != domain.Hash(plainFile) {
		t.Fatalf("unexpected plain report: %+v", plainReport)
	}

	// Rejection paths: forbidden output roots, traversal, symlink vault, hardlink source, overlap, bad CLI flags.
	if err := os.Link(filepath.Join(vault, "works/essay.md"), filepath.Join(vault, "wiki/hard.md")); err != nil {
		t.Fatal(err)
	}
	vaultLink := filepath.Join(t.TempDir(), "vault-symlink")
	if err := os.Symlink(vault, vaultLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(vault, "works/essay.md"), filepath.Join(vault, "wiki/sym.md")); err != nil {
		t.Fatal(err)
	}

	missingVault := filepath.Join(t.TempDir(), "nonexistent-host-vault")
	rejectCases := []struct {
		name string
		args []string
	}{
		{"missing_vault_dir", []string{"qbase", "inspect", "--vault", missingVault, "--project-dir", "projects/ledger"}},
		{"forbidden_raw", []string{"qbase", "inspect", "--vault", vault, "--project-dir", "raw/samples"}},
		{"forbidden_works", []string{"qbase", "inspect", "--vault", vault, "--project-dir", "works/book"}},
		{"forbidden_daily", []string{"qbase", "inspect", "--vault", vault, "--project-dir", "daily/2026"}},
		{"forbidden_inbox", []string{"qbase", "inspect", "--vault", vault, "--project-dir", "inbox/items"}},
		{"forbidden_qbase", []string{"qbase", "inspect", "--vault", vault, "--project-dir", ".qbase/data"}},
		{"forbidden_blobs", []string{"qbase", "inspect", "--vault", vault, "--project-dir", "assets/blobs"}},
		{"forbidden_root", []string{"qbase", "inspect", "--vault", vault, "--project-dir", "."}},
		{"traversal", []string{"qbase", "inspect", "--vault", vault, "--project-dir", "projects/../works"}},
		{"symlink_vault", []string{"qbase", "inspect", "--vault", vaultLink, "--project-dir", "projects/ledger"}},
		{"symlink_vault_slash", []string{"qbase", "inspect", "--vault", vaultLink + "/", "--project-dir", "projects/ledger"}},
		{"symlink_source", []string{"qbase", "inspect", "--vault", vault, "--project-dir", "projects/ledger", "--source", "wiki/sym.md"}},
		{"hardlink_source", []string{"qbase", "inspect", "--vault", vault, "--project-dir", "projects/ledger", "--source", "wiki/hard.md"}},
		{"source_from_works", []string{"qbase", "inspect", "--vault", vault, "--project-dir", "projects/ledger", "--source", "works/essay.md"}},
		{"overlap_parent_dir", []string{"qbase", "inspect", "--vault", vault, "--project-dir", "projects/ledger", "--source-dir", "projects/ledger"}},
		{"missing_vault_flag", []string{"qbase", "inspect", "--project-dir", "projects/ledger"}},
		{"duplicate_vault_flag", []string{"qbase", "inspect", "--vault", vault, "--vault", vault, "--project-dir", "projects/ledger"}},
		{"unknown_subcommand", []string{"qbase", "unknown"}},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, err := runBeanNoCreds(bin, tc.args...)
			if err == nil {
				t.Fatalf("expected failure for %s, got stdout=%q", tc.name, out)
			}
			if out != "" {
				t.Fatalf("expected empty stdout on failure for %s, got %q", tc.name, out)
			}
			if strings.TrimSpace(errOut) == "" {
				t.Fatalf("expected diagnostic stderr on failure for %s", tc.name)
			}
			if strings.Contains(errOut, vault) || strings.Contains(errOut, vaultLink) || strings.Contains(errOut, missingVault) {
				t.Fatalf("stderr leaked absolute host vault path for %s: %q", tc.name, errOut)
			}
		})
	}
}
