package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/outbox"
	"github.com/jackc/pgx/v5"
)

func qaApprovedOutboxCode() []byte {
	return bytes.Replace(coding.Baseline, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
}

type qaOutboxTrace struct {
	start, complete, publish, lost atomic.Int32
}

func (tr *qaOutboxTrace) snapshot() [4]int32 {
	return [4]int32{tr.start.Load(), tr.complete.Load(), tr.publish.Load(), tr.lost.Load()}
}

func qaOutboxProxy(t *testing.T, addr string, alter func(*http.Response) error) (*httptest.Server, *qaOutboxTrace) {
	t.Helper()
	tr := &qaOutboxTrace{}
	rp := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: addr})
	rp.ModifyResponse = alter
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			tr.start.Add(1)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/complete"):
			tr.complete.Add(1)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/publish"):
			tr.publish.Add(1)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/lost"):
			tr.lost.Add(1)
		}
		rp.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s, tr
}

func qaOutboxCurrent(t *testing.T, ctx context.Context, f *fixture) domain.Inspection {
	t.Helper()
	c := client.Client{Addr: f.addr, Token: f.main}
	var job domain.Inspection
	if err := c.Value(ctx, http.MethodGet, "/v1/threads/ledger/deliveries/1", nil, &job); err != nil {
		t.Fatal(err)
	}
	if job.Run != 1 || !domain.ValidRequestKey(job.Attempt) {
		t.Fatalf("invalid fixture Run/attempt: %d %q", job.Run, job.Attempt)
	}
	return job
}

func qaOutboxCounts(t *testing.T, ctx context.Context, f *fixture) [4]int {
	t.Helper()
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var c [4]int
	err = db.QueryRow(ctx, "SELECT count(*) FILTER (WHERE kind='started'), count(*) FILTER (WHERE kind='needs_check'), count(*) FILTER (WHERE kind='delivered'), count(*) FILTER (WHERE kind='accepted') FROM bean_events WHERE run_id=1").
		Scan(&c[0], &c[1], &c[2], &c[3])
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func qaOutboxPath(root, attempt, name string) string {
	return filepath.Join(root, "pending", "run-1", attempt, name)
}

func qaOutboxFile(t *testing.T, path string, want []byte) {
	t.Helper()
	b, err := os.ReadFile(path)
	if want == nil {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected absent %s, read error %v", filepath.Base(path), err)
		}
		return
	}
	if err != nil || !bytes.Equal(b, want) {
		t.Fatalf("wrong local bytes in %s: %v", filepath.Base(path), err)
	}
}

func qaOutboxRetry(ctx context.Context, prog, addr, token, local, attempt string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, prog, "retry-result", "1", attempt)
	cmd.Dir = local
	cmd.Env = []string{"BEAN_ADDR=" + addr, "BEAN_TOKEN=" + token, "BEAN_OUTBOX=" + local, "GORACE=" + os.Getenv("GORACE")}
	return cmd.CombinedOutput()
}

func qaRecoveredOutbox(t *testing.T, ctx context.Context, f *fixture, prog, dir, attempt, wantReceipt string, code []byte) {
	t.Helper()
	raw, err := qaOutboxRetry(ctx, prog, f.addr, f.worker, dir, attempt)
	var got outbox.Returned
	hash := domain.Hash(code)
	expected := domain.ResultReceipt{Run: 1, Attempt: attempt, Hash: hash, State: wantReceipt}
	if err != nil || json.Unmarshal(raw, &got) != nil || got.Receipt != expected || got.Write.Path != domain.CodingFile(1) {
		t.Fatalf("recover original outbox: %v %s", err, raw)
	}
	qaOutboxFile(t, qaOutboxPath(dir, attempt, "candidate.go"), nil)
	qaOutboxFile(t, qaOutboxPath(dir, attempt, "sha256"), []byte(hash))
	fileIs(t, f.root, got.Write.Path, string(code))
	after := qaOutboxCurrent(t, ctx, f)
	if after.Attempt != attempt || after.OutputHash != hash || after.AcceptedBy != "" ||
		qaOutboxCounts(t, ctx, f) != [4]int{1, 0, 1, 0} {
		t.Fatalf("recovery changed Run, attempt or delivery count: %v", after.Delivery)
	}
	t.Logf("retry-result run=1 attempt=%s response=%s candidate=%d bytes sha256=%s delivered=1 accepted=0", attempt, wantReceipt, len(code), hash)
}

func qaRunWithDiskFault(t *testing.T, ctx context.Context, f *fixture, addr, dir, mode, marker, digest string) ([]byte, []byte, error) {
	t.Helper()
	fakeDir := t.TempDir()
	stub, err := os.ReadFile(filepath.Join(os.Getenv("BEAN_PR22_FIXTURE_BIN"), "codex"))
	if err != nil {
		t.Fatal(err)
	}
	put(t, fakeDir, "mode", mode)
	if err := os.WriteFile(filepath.Join(fakeDir, "codex"), stub, 0700); err != nil {
		t.Fatal(err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, os.Getenv("BEAN_QA_INJECTED_BIN"), "live-code", "1", digest, "--scripted")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"BEAN_TOKEN=" + f.main, "BEAN_EXECUTOR_TOKEN=" + f.worker, "BEAN_ADDR=" + addr, "BEAN_OUTBOX=" + dir,
		"HOME=" + os.Getenv("HOME"), "PATH=" + fakeDir + ":" + os.Getenv("PATH"),
		"CODEX_HOME=" + os.Getenv("BEAN_PR22_FIXTURE_HOME"), "XDG_CACHE_HOME=" + t.TempDir(),
		"BEAN_GO=" + goBin, "BEAN_GO_CACHE=" + filepath.Join(cache, "go-build"), "GORACE=" + os.Getenv("GORACE"),
		"BEAN_TEST_CANARY=" + filepath.Join(f.root, "private/unselected.md"),
		"BEAN_QA_OUTBOX_FAULT=" + mode, "BEAN_QA_OUTBOX_TRACE=" + marker,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		t.Fatal(ctx.Err())
	}
	output, e := os.ReadFile(filepath.Join(fakeDir, "fault-observed"))
	if e != nil || !bytes.Contains(output, []byte("input/output error")) {
		t.Fatalf("fixed app-server did not observe EIO: %v; stdout=%q stderr=%q", e, stdout.String(), stderr.String())
	}
	return stdout.Bytes(), stderr.Bytes(), err
}

func TestLauncherLocalOutboxIOBoundary(t *testing.T) {
	code := qaApprovedOutboxCode()
	hash := domain.Hash(code)
	for _, mode := range []string{"durable-read-eio", "partial-save-eio"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			f := codingProject(t)
			sel, _ := codePlan(t, f)
			dir := t.TempDir()
			marker := filepath.Join(t.TempDir(), "injected")
			front, trace := qaOutboxProxy(t, f.addr, nil)
			_, stderr, err := qaRunWithDiskFault(t, ctx, f, strings.TrimPrefix(front.URL, "http://"), dir, mode, marker, sel.Digest)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("faulted launcher must exit 1: %v %s", err, stderr)
			}
			job := qaOutboxCurrent(t, ctx, f)
			onDisk, err := os.ReadFile(marker)
			if err != nil || !bytes.Contains(onDisk, []byte(hash)) {
				t.Fatalf("missing QA first-fault receipt: %v %s", err, onDisk)
			}
			qaOutboxFile(t, qaOutboxPath(dir, job.Attempt, "sha256"), []byte(hash))
			events := qaOutboxCounts(t, ctx, f)
			network := trace.snapshot()
			t.Logf("fault=%s state=%s trace[start complete publish lost]=%v events[start needs_check delivered accepted]=%v receipt=%s",
				mode, job.RunState, network, events, strings.TrimSpace(string(onDisk)))
			t.Logf("faulted CLI stderr: %s", strings.TrimSpace(string(stderr)))
			if mode == "partial-save-eio" {
				qaOutboxFile(t, qaOutboxPath(dir, job.Attempt, "candidate.go"), nil)
				if network != [4]int32{1, 0, 0, 1} || events != [4]int{1, 1, 0, 0} || job.RunState != "needs_check" {
					t.Fatal("a failed second write lost the manifest, reported a result or misclassified the attempt")
				}
				return
			}
			qaOutboxFile(t, qaOutboxPath(dir, job.Attempt, "candidate.go"), code)
			hint := "bean retry-result 1 " + job.Attempt
			if network != [4]int32{1, 0, 0, 0} || events != [4]int{1, 0, 0, 0} || job.RunState != "running" ||
				strings.Count(string(stderr), hint) != 1 {
				t.Fatal("fully persisted post-write EIO must keep the original recoverable and must not record loss")
			}
			f.stop()
			f.start()
			qaRecoveredOutbox(t, ctx, f, os.Getenv("BEAN_QA_NORMAL_BIN"), dir, job.Attempt, "applied", code)
		})
	}
}

func qaWrongOutboxReply(mode string) func(*http.Response) error {
	return func(r *http.Response) error {
		path := r.Request.URL.Path
		if r.Request.Method != http.MethodPut || r.StatusCode != http.StatusOK {
			return nil
		}
		wrongResult := mode == "wrong-result-attempt" && strings.HasSuffix(path, "/complete")
		wrongPublish := mode == "wrong-write-path" && strings.HasSuffix(path, "/publish")
		if !wrongResult && !wrongPublish {
			return nil
		}
		var payload map[string]any
		err := json.NewDecoder(r.Body).Decode(&payload)
		r.Body.Close()
		if err != nil {
			return err
		}
		if wrongResult {
			payload["attempt_id"] = "another-attempt"
		} else {
			payload["actual_path"] = "bean-deliveries/run-2/ledger/range.go"
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Set("Content-Length", fmt.Sprint(len(body)))
		return nil
	}
}

func TestUnverifiedPendingOutboxStaysLocal(t *testing.T) {
	code := qaApprovedOutboxCode()
	digest := []byte(domain.Hash(code))
	for _, tc := range []struct {
		name         string
		code, digest []byte
		sends        [4]int32
		delivered    int
	}{
		{name: "missing-candidate", digest: digest},
		{name: "missing-manifest", code: code},
		{name: "edited-manifest", code: code, digest: []byte(domain.Hash([]byte("replacement digest")))},
		{name: "edited-code", code: []byte("locally changed Go bytes\n"), digest: digest},
		{name: "wrong-result-attempt", code: code, digest: digest, sends: [4]int32{0, 1, 0, 0}, delivered: 1},
		{name: "wrong-write-path", code: code, digest: digest, sends: [4]int32{0, 1, 1, 0}, delivered: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := codingProject(t)
			sel, _ := codePlan(t, f)
			f.call(f.main, "", "delegate", "1", sel.Digest)
			worker := client.Client{Addr: f.addr, Token: f.worker}
			var w domain.Work
			if err := worker.Value(ctx, http.MethodPost, "/v1/runs/1/claim", nil, &w); err != nil {
				t.Fatal(err)
			}
			if _, err := worker.Call(ctx, http.MethodPost, "/v1/runs/1/start", map[string]string{"sha256": w.InputHash}); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			codePath := qaOutboxPath(dir, w.Attempt, "candidate.go")
			hashPath := qaOutboxPath(dir, w.Attempt, "sha256")
			if err := os.MkdirAll(filepath.Dir(codePath), 0700); err != nil {
				t.Fatal(err)
			}
			if tc.code != nil {
				if err := os.WriteFile(codePath, tc.code, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.digest != nil {
				if err := os.WriteFile(hashPath, tc.digest, 0600); err != nil {
					t.Fatal(err)
				}
			}
			front, tr := qaOutboxProxy(t, f.addr, qaWrongOutboxReply(tc.name))
			prog := os.Getenv("BEAN_QA_NORMAL_BIN")
			raw, err := qaOutboxRetry(ctx, prog, strings.TrimPrefix(front.URL, "http://"), f.worker, dir, w.Attempt)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("unverified result did not fail cleanly: %v %s", err, raw)
			}
			if tc.sends[1] != 0 && !bytes.Contains(raw, []byte("artifact_mismatch")) {
				t.Fatalf("wrong receipt did not report mismatch: %s", raw)
			}
			qaOutboxFile(t, codePath, tc.code)
			qaOutboxFile(t, hashPath, tc.digest)
			got := tr.snapshot()
			counts := qaOutboxCounts(t, ctx, f)
			view := qaOutboxCurrent(t, ctx, f)
			if got != tc.sends || counts != [4]int{1, 0, tc.delivered, 0} || view.Attempt != w.Attempt {
				t.Fatalf("unverified outbox changed delivery: sends=%v events=%v run=%v", got, counts, view.Delivery)
			}
			if tc.sends[2] == 0 && (view.ActualPath != "" || view.WriteState != "pending") {
				t.Fatalf("unverified outbox was written: %s", view.ActualPath)
			}
			if tc.sends[1] == 0 && (view.RunState != "running" || view.OutputHash != "") {
				t.Fatalf("unreadable or locally changed outbox transmitted a result: %v", view.Delivery)
			}
			fileIs(t, f.root, coding.Path, string(coding.Baseline))
			t.Logf("fault=%s trace[start complete publish lost]=%v events[start needs_check delivered accepted]=%v surviving local bytes preserved",
				tc.name, got, counts)
			if tc.sends[1] != 0 {
				qaRecoveredOutbox(t, ctx, f, prog, dir, w.Attempt, "already_applied", code)
			}
		})
	}
}
