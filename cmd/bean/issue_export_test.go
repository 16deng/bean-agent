//go:build linux || darwin

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestIssueExportCLI(t *testing.T) {
	f := titleProject(t)
	h := plan(t, f, true)
	queued := f.call(f.main, "", "delegate", "1", h)
	id := strconv.Itoa(int(queued["run_id"].(float64)))
	out, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(out, 0700); err != nil {
		t.Fatal(err)
	}
	prog, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := func(token string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, prog, args...)
		cmd.Dir = f.root
		cmd.Env = []string{"BEAN_TEST_CLI=1", "BEAN_ADDR=" + f.addr, "BEAN_TOKEN=" + token}
		return cmd.Output()
	}
	reject := func(label, token, code string, args []string) {
		t.Helper()
		b, err := run(token, args...)
		ee, ok := err.(*exec.ExitError)
		if !ok || len(b) != 0 || !strings.Contains(string(ee.Stderr), code) {
			t.Fatalf("%s: expected %s without stdout", label, code)
		}
	}
	empty := func() {
		t.Helper()
		entries, err := os.ReadDir(out)
		if err != nil || len(entries) != 0 {
			t.Fatal("expected empty output directory")
		}
	}
	issue := strconv.Itoa(int(queued["issue_id"].(float64)))
	args := []string{"export", id, issue, "pending", "1", expectedHash, out}
	reject("pending", f.main, "artifact_pending", args)
	empty()
	f.call(f.worker, "", "fixture-worker", id)
	written := f.call(f.main, "", "delivery", id)
	args[3] = written["attempt_id"].(string)
	reject("unsigned", f.main, "invalid_state", args)
	empty()
	signed := f.call(f.main, "", "accept", id, expectedHash)
	for _, tc := range []struct {
		label, value, code string
		index              int
	}{
		{"run_id", "0", "run_id", 1},
		{"issue_id", strconv.Itoa(int(signed["issue_id"].(float64)) + 1), "artifact_mismatch", 2},
		{"attempt_id", args[3] + "x", "attempt_mismatch", 3},
		{"revision", "2", "artifact_mismatch", 4},
		{"sha256", domain.Hash(nil), "artifact_mismatch", 5},
	} {
		bad := append([]string(nil), args...)
		bad[tc.index] = tc.value
		reject(tc.label, f.main, tc.code, bad)
		empty()
	}
	reject("worker", f.worker, "scope_denied", args)
	empty()
	actual := signed["actual_path"].(string)
	put(t, f.root, actual, "changed")
	reject("actual_file", f.main, "artifact_pending", args)
	empty()
	put(t, f.root, actual, after)
	if err := os.Chmod(out, 0770); err != nil {
		t.Fatal(err)
	}
	reject("shared writable directory", f.main, "scope_denied", args)
	empty()
	if err := os.Chmod(out, 0755); err != nil {
		t.Fatal(err)
	}
	later := f.call(f.main, "", "draft", "later", "main", "version")
	f.call(f.owner, "", "approve", "2", later["sha256"].(string))
	next := f.call(f.main, "", "delegate", "2", later["sha256"].(string))
	nextRun := strconv.Itoa(int(next["run_id"].(float64)))
	nextFile := f.call(f.worker, "", "fixture-worker", nextRun)
	f.call(f.main, "", "accept", nextRun, nextFile["candidate_sha256"].(string))
	opened, err := run(f.main, "open", id)
	if err != nil || string(opened) != after {
		t.Fatal("open: unexpected delivery")
	}
	readZip := func() ([]byte, string) {
		t.Helper()
		r := f.call(f.main, "", args...)
		path := filepath.Join(out, fmt.Sprintf("bean-run-%s-%s.zip", id, expectedHash))
		if r["file"] != path {
			t.Fatal("file: unexpected archive path")
		}
		if r["durability_confirmed"] != true {
			t.Fatal("durability_confirmed: expected true")
		}
		b, err := os.ReadFile(path)
		if err != nil || r["zip_sha256"] != domain.Hash(b) {
			t.Fatal("zip_sha256: mismatch")
		}
		return b, path
	}
	first, path := readZip()
	z, err := zip.NewReader(bytes.NewReader(first), int64(len(first)))
	if err != nil || len(z.File) != 2 {
		t.Fatal("ZIP: invalid members")
	}
	for i, name := range []string{"delivery.bin", "manifest.json"} {
		member := z.File[i]
		if member.Name != name || member.Method != zip.Store || member.Mode().Perm() != 0600 {
			t.Fatalf("%s: invalid metadata", name)
		}
		r, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if !bytes.Equal(b, opened) {
				t.Fatal("delivery.bin: differs from open")
			}
			continue
		}
		want := map[string]any{"thread_id": "ledger", "run_id": signed["run_id"], "issue_id": signed["issue_id"], "attempt_id": args[3], "revision": float64(1), "accepted_by": "main", "input_sha256": domain.Hash([]byte(before)), "output_sha256": expectedHash, "bytes": float64(len(opened))}
		var got map[string]any
		if json.Unmarshal(b, &got) != nil || len(got) != len(want) {
			t.Fatal("manifest.json: unexpected fields")
		}
		for key, value := range want {
			if got[key] != value {
				t.Fatalf("manifest.json: %s mismatch", key)
			}
		}
	}
	second, _ := readZip()
	if !bytes.Equal(first, second) {
		t.Fatal("zip_sha256: retry changed archive")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	reject("identical archive with unsafe permissions", f.main, "preimage_changed", args)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0644 {
		t.Fatalf("rejected retry changed archive permissions: %v, %v", info, err)
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(first, unchanged) {
		t.Fatalf("rejected retry changed archive bytes: %v", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	put(t, out, filepath.Base(path), "hand edit")
	reject("existing archive", f.main, "preimage_changed", args)
	fileIs(t, out, filepath.Base(path), "hand edit")
}
