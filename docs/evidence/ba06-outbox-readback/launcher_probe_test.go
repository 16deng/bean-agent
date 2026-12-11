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
	"sync"
	"testing"
	"time"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/live"
	"github.com/16deng/bean-agent/internal/outbox"
	"github.com/jackc/pgx/v5"
)

func TestMergedLauncherBoundary(t *testing.T) {
	const foregroundEOF = "foreground-eof-loss-503"
	const savedResult = "saved-result-both-acks-lost"
	const acknowledgedResult = "one-complete-reply-lost"
	fixed := bytes.Replace(coding.Baseline, []byte("day > start && day <= next"), []byte("day >= start && day < next"), 1)
	for _, tc := range []struct {
		name, state                      string
		started, lost, reported, accepted int
	}{
		{"native-disconnect", "needs_check", 1, 1, 0, 0},
		{"start-reply-502", "needs_check", 1, 1, 0, 0},
		{"start-reply-eof", "needs_check", 1, 1, 0, 0},
		{"start-refused-403", "preparing", 0, 0, 0, 0},
		{foregroundEOF, "running", 1, 1, 0, 0},
		{savedResult, "succeeded", 1, 0, 3, 0},
		{acknowledgedResult, "succeeded", 1, 0, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := codingProject(t)
			var notes [][]byte
			if tc.name == acknowledgedResult {
				notes = append(notes, []byte("# 月界\n\n包含当月首日，排除下月首日。\n"))
			}
			sel, _ := codePlan(t, f, notes...)
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()

			prog := os.Getenv("BEAN_PR22_CANDIDATE_BIN")
			fixtureBin := t.TempDir()
			stub, err := os.ReadFile(filepath.Join(os.Getenv("BEAN_PR22_FIXTURE_BIN"), "codex"))
			if err != nil {
				t.Fatal(err)
			}
			put(t, fixtureBin, "mode", tc.name)
			if err := os.WriteFile(filepath.Join(fixtureBin, "codex"), stub, 0700); err != nil {
				t.Fatal(err)
			}
			store := t.TempDir()
			box, err := outbox.Open(store)
			if err != nil {
				t.Fatal(err)
			}
			defer box.Close()
			var input *os.File
			args := []string{"live-code", "1", sel.Digest}
			cmd := exec.CommandContext(ctx, prog)
			if tc.name == foregroundEOF {
				reader, writer, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer reader.Close()
				defer writer.Close()
				if _, err := writer.WriteString("请把已批准的账本修复交给后台。\n"); err != nil {
					t.Fatal(err)
				}
				cmd.Stdin = reader
				input = writer
			} else {
				args = append(args, "--scripted")
			}
			cmd.Args = append(cmd.Args, args...)

			var mu sync.Mutex
			var claims, startPosts int
			var lostPaths []string
			var results []domain.ResultReceipt
			drop := errors.New("fixture withheld the HTTP response")
			proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: f.addr})
			proxy.ModifyResponse = func(response *http.Response) error {
				path := response.Request.URL.Path
				if path == "/v1/runs/1/start" && response.StatusCode == 200 {
					if tc.name == "start-reply-502" || tc.name == "start-reply-eof" {
						return drop
					}
					if input != nil {
						if err := input.Close(); err != nil {
							t.Error(err)
						}
					}
				}
				if response.Request.Method != "PUT" || !strings.HasSuffix(path, "/complete") {
					return nil
				}
				var receipt domain.ResultReceipt
				body, err := io.ReadAll(response.Body)
				response.Body.Close()
				if err != nil {
					return err
				}
				response.Body = io.NopCloser(bytes.NewReader(body))
				if response.StatusCode != 200 || json.Unmarshal(body, &receipt) != nil {
					t.Errorf("unexpected result receipt %d %s", response.StatusCode, body)
					return nil
				}
				pending, err := box.Load(outbox.Key{Run: receipt.Run, Attempt: receipt.Attempt})
				if err != nil || pending.Hash != receipt.Hash || !bytes.Equal(pending.Code, fixed) {
					t.Error("exact fixed bytes did not precede the result receipt", err)
				}
				mu.Lock()
				defer mu.Unlock()
				results = append(results, receipt)
				if tc.name == savedResult || len(results) == 1 {
					return drop
				}
				return nil
			}
			proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
				if !errors.Is(err, drop) {
					t.Error(err)
					http.Error(w, "unexpected fixture transport error", http.StatusBadGateway)
					return
				}
				if r.URL.Path == "/v1/runs/1/start" && tc.name != "start-reply-eof" {
					w.WriteHeader(http.StatusBadGateway)
					fmt.Fprint(w, `{"error":"upstream_reset"}`)
					return
				}
				panic(http.ErrAbortHandler)
			}
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/v1/runs/1/claim":
					mu.Lock()
					claims++
					mu.Unlock()
				case r.URL.Path == "/v1/runs/1/start":
					mu.Lock()
					startPosts++
					mu.Unlock()
					if r.Header.Get("Authorization") != "Bearer "+f.worker {
						t.Error("start was not sent by the worker")
					}
					if tc.name == "start-refused-403" {
						http.Error(w, "forbidden", http.StatusForbidden)
						return
					}
				case strings.HasSuffix(r.URL.Path, "/lost"):
					if r.Method != "PUT" || r.Header.Get("Authorization") != "Bearer "+f.main {
						t.Error("loss was not reported by main")
					}
					mu.Lock()
					lostPaths = append(lostPaths, r.URL.Path)
					mu.Unlock()
					if tc.name == foregroundEOF {
						http.Error(w, "fixture unavailable", http.StatusServiceUnavailable)
						return
					}
				}
				proxy.ServeHTTP(w, r)
			}))
			defer front.Close()

			cache, err := os.UserCacheDir()
			if err != nil {
				t.Fatal(err)
			}
			goBin, err := exec.LookPath("go")
			if err != nil {
				t.Fatal(err)
			}
			cmd.Dir = t.TempDir()
			cmd.Env = []string{
				"BEAN_TOKEN=" + f.main, "BEAN_EXECUTOR_TOKEN=" + f.worker,
				"BEAN_ADDR=" + strings.TrimPrefix(front.URL, "http://"),
				"BEAN_OUTBOX=" + store, "BEAN_TEST_CANARY=" + filepath.Join(f.root, "private/unselected.md"),
				"HOME=" + os.Getenv("HOME"), "PATH=" + fixtureBin + ":" + os.Getenv("PATH"),
				"CODEX_HOME=" + os.Getenv("BEAN_PR22_FIXTURE_HOME"), "XDG_CACHE_HOME=" + t.TempDir(),
				"BEAN_GO=" + goBin, "BEAN_GO_CACHE=" + filepath.Join(cache, "go-build"),
				"GORACE=" + os.Getenv("GORACE"),
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			runCLI := func(token, address string, args ...string) ([]byte, error) {
				recovery := exec.CommandContext(ctx, prog, args...)
				recovery.Dir = cmd.Dir
				recovery.Env = []string{"BEAN_TOKEN=" + token, "BEAN_ADDR=" + address, "BEAN_OUTBOX=" + store, "GORACE=" + os.Getenv("GORACE")}
				return recovery.CombinedOutput()
			}
			faultClient := client.Client{Addr: f.addr, Token: f.main}
			readCurrent := func() domain.Inspection {
				t.Helper()
				var job domain.Inspection
				if e := faultClient.Value(ctx, "GET", "/v1/threads/ledger/deliveries/1", nil, &job); e != nil {
					t.Fatal(e)
				}
				return job
			}
			replayLoss := func(attempt string) {
				t.Helper()
				raw, e := runCLI(f.main, f.addr, "lost", "1", attempt)
				var receipt domain.Delivery
				if e != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Run != 1 ||
					receipt.Attempt != attempt || receipt.RunState != "needs_check" {
					t.Fatalf("compiled loss recovery failed: %v %s", e, raw)
				}
			}
			err = cmd.Run()
			if tc.name == savedResult && ctx.Err() == nil {
				current := readCurrent()
				key := outbox.Key{Run: 1, Attempt: current.Attempt}
				raw, retryErr := runCLI(f.worker, strings.TrimPrefix(front.URL, "http://"), "retry-result", "1", current.Attempt)
				pending, pendingErr := box.Load(key)
				if retryErr == nil || !strings.Contains(string(raw), "complete reply") ||
					pendingErr != nil || pending.Hash != domain.Hash(fixed) || !bytes.Equal(pending.Code, fixed) {
					t.Fatalf("manual retry during ongoing reply loss did not retain the original: %v %v %s", retryErr, pendingErr, raw)
				}
				t.Logf("repeat retry-result during outage retained %d bytes sha256=%s", len(pending.Code), pending.Hash)
			}
			front.Close()
			if ctx.Err() != nil || (err == nil) != (tc.name == acknowledgedResult) {
				t.Fatalf("unexpected CLI result: %v %s %s", err, stderr.String(), stdout.String())
			}
			log := stderr.String()
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 || strings.Contains(log, "WARNING: DATA RACE") {
					t.Fatalf("unexpected exit status: %v %s", err, log)
				}
			}
			inspect := func() domain.Inspection {
				t.Helper()
				var v domain.Inspection
				c := client.Client{Addr: f.addr, Token: f.main}
				if err := c.Value(ctx, "GET", "/v1/threads/ledger/deliveries/1", nil, &v); err != nil {
					t.Fatal(err)
				}
				if v.Run != 1 || v.RunState != tc.state || !domain.ValidRequestKey(v.Attempt) {
					t.Fatalf("unexpected control state: run=%d state=%q attempt=%q\n%s", v.Run, v.RunState, v.Attempt, log)
				}
				return v
			}
			job := inspect()
			attempt := job.Attempt
			key := outbox.Key{Run: job.Run, Attempt: attempt}
			mu.Lock()
			defer mu.Unlock()
			if claims != 1 || startPosts != 1 || len(lostPaths) != tc.lost || len(results) != tc.reported {
				t.Fatalf("unexpected proxy trace claim=%d start=%d lost=%v reports=%v\n%s", claims, startPosts, lostPaths, results, log)
			}
			if tc.lost != 0 && lostPaths[0] != fmt.Sprintf("/v1/runs/1/attempts/%s/lost", attempt) {
				t.Fatal(lostPaths)
			}
			sessions, err := os.ReadFile(filepath.Join(fixtureBin, "sessions"))
			if err != nil || strings.Count(string(sessions), "main\n") != 1 || strings.Count(string(sessions), "worker\n") > 1 {
				t.Fatalf("expected one coordinator and at most one worker: %q %v", sessions, err)
			}
			switch tc.name {
			case "native-disconnect", "start-reply-502", "start-reply-eof":
				hint := fmt.Sprintf("Run 1 attempt %s needs_check:", attempt)
				if strings.Count(log, hint) != 1 {
					t.Fatal(log)
				}
				if tc.name == "native-disconnect" && (!strings.Contains(log, "Codex disconnected") || !strings.Contains(string(sessions), "worker\n")) {
					t.Fatal(log, string(sessions))
				}
				if tc.name == "start-reply-502" && (!strings.Contains(log, "upstream_reset") || strings.Contains(string(sessions), "worker\n")) {
					t.Fatal(log, string(sessions))
				}
				if tc.name == "start-reply-eof" && (!strings.Contains(log, "complete reply") || strings.Contains(string(sessions), "worker\n")) {
					t.Fatal(log, string(sessions))
				}
				f.stop()
				f.start()
				replayLoss(attempt)
				replayLoss(attempt)
				restarted := client.Client{Addr: f.addr, Token: f.worker}
				if _, startErr := restarted.Call(ctx, http.MethodPost, "/v1/runs/1/start", map[string]string{"sha256": job.InputHash}); startErr != domain.WrongState {
					t.Fatalf("same attempt could still start: %v", startErr)
				}
				if reopened := inspect(); reopened.Attempt != attempt || reopened.OutputHash != "" || reopened.ActualPath != "" {
					t.Fatal("loss altered after restart", reopened.Delivery)
				}
				f.call(f.main, "invalid_state", "delegate", "1", sel.Digest, "--key", "unexpected-replacement")
			case "start-refused-403":
				if !strings.Contains(log, "invalid BeanAgent error response") || strings.Contains(log, "bean lost") ||
					strings.Contains(log, "needs_check") || strings.Contains(string(sessions), "worker\n") {
					t.Fatal(log, string(sessions))
				}
			case foregroundEOF:
				hint := "bean lost 1 " + attempt
				if strings.Count(log, hint) != 1 || !strings.Contains(log, "terminal closed") || strings.Contains(log, "needs_check") {
					t.Fatal(log)
				}
			case savedResult:
				hint := "bean retry-result 1 " + attempt
				pending, err := box.Load(key)
				if strings.Count(log, hint) != 1 || strings.Contains(log, "bean lost") || err != nil ||
					!bytes.Equal(pending.Code, fixed) || pending.Hash != domain.Hash(fixed) || job.ActualPath != "" {
					t.Fatalf("saved result path: %v %s", err, log)
				}
				f.stop()
				f.start()
				if reopened := inspect(); reopened.Attempt != attempt || reopened.OutputHash != pending.Hash {
					t.Fatal("saved result was lost across restart", reopened.Delivery)
				}
				retry := exec.CommandContext(ctx, prog, "retry-result", "1", attempt)
				retry.Dir = cmd.Dir
				retry.Env = []string{"BEAN_TOKEN=" + f.worker, "BEAN_ADDR=" + f.addr, "BEAN_OUTBOX=" + store, "GORACE=" + os.Getenv("GORACE")}
				raw, err := retry.CombinedOutput()
				var v outbox.Returned
				if err != nil || json.Unmarshal(raw, &v) != nil ||
					v.Receipt != (domain.ResultReceipt{Run: 1, Attempt: attempt, Hash: pending.Hash, State: "already_applied"}) ||
					v.Write.Path != domain.CodingFile(1) {
					t.Fatalf("invalid retry result: %v %s", err, raw)
				}
				fileIs(t, f.root, v.Write.Path, string(fixed))
			case acknowledgedResult:
				var report live.Report
				err := json.Unmarshal(stdout.Bytes(), &report)
				if err != nil || report.ForegroundReply != "42" || report.Main.ID == report.Worker.ID ||
					report.Delivery.AcceptedHash != domain.Hash(fixed) || report.Delivery.AcceptedBy != "main" {
					t.Fatalf("invalid foreground report: %v %s", err, stdout.String())
				}
				events := make(map[string]bool)
				for _, event := range report.Events {
					events[event.Action] = true
				}
				if !events["read_approved_knowledge"] || !events["retry_saved_code_after_missing_reply"] || !events["model_signed_exact_version"] {
					t.Fatal(events)
				}
				fileIs(t, f.root, job.ActualPath, string(fixed))
			}
			if tc.reported != 0 {
				for i := range results {
					want := "already_applied"
					if i == 0 {
						want = "applied"
					}
					expected := domain.ResultReceipt{Run: 1, Attempt: attempt, Hash: domain.Hash(fixed), State: want}
					if results[i] != expected {
						t.Fatal(results)
					}
				}
				if job.Tests == nil || job.Tests.Before.Exit != 1 || job.Tests.After.Exit != 0 {
					t.Fatal("missing real red and green Go test receipts", job.Tests)
				}
			}
			if _, err := box.Load(key); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unexpected outstanding outbox file", err)
			}
			if stats := f.call(f.main, "", "status"); stats["run_count"] != 1.0 {
				t.Fatal(stats)
			}
			fileIs(t, f.root, coding.Path, string(coding.Baseline))
			db, err := pgx.Connect(ctx, f.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close(ctx)
			var started, held, delivered, accepted int
			if err := db.QueryRow(ctx, `SELECT count(*) FILTER (WHERE kind='started'),
				count(*) FILTER (WHERE kind='needs_check' AND actor='main' AND detail=$1),
				count(*) FILTER (WHERE kind='delivered'), count(*) FILTER (WHERE kind='accepted')
				FROM bean_events WHERE run_id=1`, attempt).Scan(&started, &held, &delivered, &accepted); err != nil {
				t.Fatal(err)
			}
			wantHeld, wantDelivered := 0, 0
			if tc.state == "needs_check" {
				wantHeld = 1
			}
			if tc.reported != 0 {
				wantDelivered = 1
			}
			if started != tc.started || held != wantHeld || delivered != wantDelivered || accepted != tc.accepted {
				t.Fatal("wrong persisted event counts", started, held, delivered, accepted)
			}
			if tc.name == foregroundEOF {
				replayLoss(attempt)
				replayLoss(attempt)
				var heldAfter int
				if err := db.QueryRow(ctx, "SELECT count(*) FROM bean_events WHERE run_id=1 AND kind='needs_check' AND detail=$1", attempt).Scan(&heldAfter); err != nil || heldAfter != 1 {
					t.Fatalf("EOF recovery did not register one loss on the same attempt: %d %v", heldAfter, err)
				}
				t.Logf("manual recovery after EOF marked the original attempt once")
			}
			t.Logf("Run 1 attempt=%s state=%s claims=%d started=%d loss_requests=%d loss_events=%d reports=%d deliveries=%d signatures=%d sha256=%s sessions=%q",
				attempt, tc.state, claims, started, len(lostPaths), held, len(results), delivered, accepted, job.OutputHash, sessions)
			t.Logf("CLI diagnostic: %s", strings.TrimSpace(log))
		})
	}
}
