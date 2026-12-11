package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/live"
	"github.com/16deng/bean-agent/internal/outbox"
	"github.com/jackc/pgx/v5"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIndependentLiveFailures(t *testing.T) {
	for _, mode := range []string{"explicit-reject", "persistent-loss", "change-after-open"} {
		t.Run(mode, func(t *testing.T) {
			if os.Getenv("BEAN_QA_REAL_FAILS") != "1" {
				t.Skip("real model opt-in")
			}
			f := codingProject(t)
			sel, _ := codePlan(t, f)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
			defer cancel()
			spool := t.TempDir()
			t.Setenv("BEAN_OUTBOX", spool)
			type send struct {
				Attempt, Hash string
				Bytes         int
			}
			var mu sync.Mutex
			var offers []send
			var got []domain.ResultReceipt
			var rejects, signs []int
			var writes []domain.WriteReceipt
			var verificationErrs []string
			triggers := 0
			edited := []byte("// a human changed this delivered copy before acceptance\n")
			target := "bean-deliveries/run-1/ledger/range.go"
			proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: f.addr})
			drop := errors.New("fixture lost already-committed ack")
			proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, e error) {
				if errors.Is(e, drop) {
					panic(http.ErrAbortHandler)
				}
				http.Error(w, "test relay failed", 502)
			}
			proxy.ModifyResponse = func(res *http.Response) error {
				data, e := io.ReadAll(res.Body)
				res.Body.Close()
				if e != nil {
					return e
				}
				path := res.Request.URL.Path
				mu.Lock()
				defer mu.Unlock()
				switch {
				case res.Request.Method == "PUT" && strings.HasSuffix(path, "/complete"):
					if res.StatusCode == 200 {
						var a domain.ResultReceipt
						if e = json.Unmarshal(data, &a); e != nil {
							return e
						}
						got = append(got, a)
						if mode == "persistent-loss" {
							return drop
						}
					} else {
						rejects = append(rejects, res.StatusCode)
						if !bytes.Contains(data, []byte("artifact_mismatch")) {
							verificationErrs = append(verificationErrs, "upstream did not reject invalid result")
						}
					}
				case res.Request.Method == "PUT" && strings.HasSuffix(path, "/publish"):
					var a domain.WriteReceipt
					if e = json.Unmarshal(data, &a); e != nil || res.StatusCode != 200 {
						return fmt.Errorf("no genuine writeback: %v", e)
					}
					writes = append(writes, a)
				case res.Request.Method == "GET" && path == "/v1/threads/ledger/deliveries/1" && res.StatusCode == 200 && mode == "change-after-open" && triggers == 0:
					var d domain.Inspection
					if e = json.Unmarshal(data, &d); e != nil {
						return e
					}
					if d.WriteState == "written" && len(d.File) > 0 && d.IssueState == "awaiting_acceptance" {
						b, e := os.ReadFile(filepath.Join(f.root, target))
						if e != nil || d.ActualPath != target || !bytes.Equal(b, d.File) || domain.Hash(b) != d.OutputHash {
							return fmt.Errorf("fixture saw no current version")
						}
						if e = os.WriteFile(filepath.Join(f.root, target), edited, 0600); e != nil {
							return e
						}
						triggers++
					}
				case res.Request.Method == "POST" && strings.HasSuffix(path, "/accept"):
					signs = append(signs, res.StatusCode)
					if res.StatusCode != 409 || !bytes.Contains(data, []byte("artifact_pending")) {
						verificationErrs = append(verificationErrs, "server did not reject edited delivery")
					}
				}
				res.Body = io.NopCloser(bytes.NewReader(data))
				res.ContentLength = int64(len(data))
				res.Header.Set("Content-Length", strconv.Itoa(len(data)))
				return nil
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == "PUT" && strings.HasSuffix(req.URL.Path, "/complete") {
					b, e := io.ReadAll(req.Body)
					req.Body.Close()
					if e != nil {
						http.Error(w, "fixture read failed", 500)
						return
					}
					var body struct {
						Hash string `json:"sha256"`
						Code []byte `json:"candidate"`
					}
					if e = json.Unmarshal(b, &body); e != nil {
						http.Error(w, "fixture parse failed", 500)
						return
					}
					parts := strings.Split(req.URL.Path, "/")
					if len(parts) != 7 {
						http.Error(w, "unexpected path", 500)
						return
					}
					at := parts[5]
					code, e1 := os.ReadFile(filepath.Join(spool, "pending/run-1", at, "candidate.go"))
					mark, e2 := os.ReadFile(filepath.Join(spool, "pending/run-1", at, "sha256"))
					mu.Lock()
					offers = append(offers, send{at, body.Hash, len(body.Code)})
					if e1 != nil || e2 != nil || !bytes.Equal(code, body.Code) || string(mark) != body.Hash || domain.Hash(code) != body.Hash || !coding.Safe(code) || bytes.Equal(code, coding.Baseline) {
						verificationErrs = append(verificationErrs, "genuine outgoing bytes did not match private disk and marker")
					}
					mu.Unlock()
					if mode == "explicit-reject" {
						body.Hash = domain.Hash([]byte("test stand-in for a mismatched submitted digest"))
						b, e = json.Marshal(body)
						if e != nil {
							http.Error(w, "fixture encode failed", 500)
							return
						}
					}
					req.Body = io.NopCloser(bytes.NewReader(b))
					req.ContentLength = int64(len(b))
					req.Header.Set("Content-Length", strconv.Itoa(len(b)))
				}
				proxy.ServeHTTP(w, req)
			}))
			defer server.Close()
			addr := strings.TrimPrefix(server.URL, "http://")
			opts := live.Options{Main: client.Client{Addr: addr, Token: f.main}, Worker: client.Client{Addr: addr, Token: f.worker}, Selection: sel, Canary: filepath.Join(f.root, "private/unselected.md"), Hold: true}
			result, runErr := live.Run(ctx, opts)
			server.Close()
			mu.Lock()
			defer mu.Unlock()
			if result.Main.ID == "" || result.Worker.ID == "" || result.Main.ID == result.Worker.ID || !strings.Contains(result.ForegroundReply, "42") || len(verificationErrs) > 0 || len(offers) == 0 {
				t.Fatalf("no two working native sessions/onsend checks main=%s worker=%s err=%v observations=%v checks=%v", result.Main.ID, result.Worker.ID, runErr, offers, verificationErrs)
			}
			first := offers[0]
			for _, o := range offers {
				if o != first {
					t.Fatal("subsequent bytes did not match first")
				}
			}
			if runErr == nil {
				t.Fatal("live.Run succeeded despite fixture failure")
			}
			var workerEvents, mainEvents []string
			for _, event := range result.Events {
				if event.Role == "worker" {
					workerEvents = append(workerEvents, event.Action)
				} else if event.Role == "main" {
					mainEvents = append(mainEvents, event.Action)
				}
			}
			contains := func(items []string, want string) bool {
				for _, x := range items {
					if x == want {
						return true
					}
				}
				return false
			}
			if !contains(workerEvents, "saved_tested_code") || contains(mainEvents, "model_signed_exact_version") {
				t.Fatalf("inconsistent events: %v %v", workerEvents, mainEvents)
			}
			wantDelivered := 1
			wantState := "awaiting_acceptance"
			wantSaved := mode != "change-after-open"
			b, e := outbox.Open(spool)
			if e != nil {
				t.Fatal(e)
			}
			defer b.Close()
			p, loadErr := b.Load(outbox.Key{Run: 1, Attempt: first.Attempt})
			if wantSaved {
				if loadErr != nil || p.Hash != first.Hash || len(p.Code) != first.Bytes {
					t.Fatal("pending source not recoverable", loadErr)
				}
				tested, e := coding.Test(ctx, p.Code)
				if e != nil || tested.Exit != 0 {
					t.Fatal("persisted source did not pass Go", e)
				}
				if !strings.Contains(runErr.Error(), "worker result pending; reconnect with bean retry-result 1 "+first.Attempt) {
					t.Fatalf("recovery hint unavailable: %s", runErr)
				}
				if len(writes) > 0 || triggers != 0 || len(signs) > 0 {
					t.Fatal("unexpected publication/signature")
				}
				if _, e := os.Stat(filepath.Join(f.root, target)); !errors.Is(e, os.ErrNotExist) {
					t.Fatal("unexpected project version", e)
				}
			} else if !errors.Is(loadErr, os.ErrNotExist) {
				t.Fatal("successful prior worker write not confirmed", loadErr)
			}
			fileIs(t, f.root, coding.Path, string(coding.Baseline))
			switch mode {
			case "explicit-reject":
				wantDelivered = 0
				wantState = "open"
				if len(offers) != 1 || len(got) != 0 || !reflect.DeepEqual(rejects, []int{409}) || contains(workerEvents, "retry_saved_code_after_missing_reply") {
					t.Fatalf("the explicit refusal was retried/lost %+v %+v %v %v", offers, got, rejects, workerEvents)
				}
			case "persistent-loss":
				if len(offers) != 2 || len(got) != 2 || got[0] != (domain.ResultReceipt{Run: 1, Attempt: first.Attempt, Hash: first.Hash, State: "applied"}) || got[1] != (domain.ResultReceipt{Run: 1, Attempt: first.Attempt, Hash: first.Hash, State: "already_applied"}) || !contains(workerEvents, "retry_saved_code_after_missing_reply") {
					t.Fatalf("wrong repeated loss evidence: %v %v %v", offers, got, workerEvents)
				}
			case "change-after-open":
				if len(offers) != 1 || len(writes) != 1 || writes[0] != (domain.WriteReceipt{Run: 1, Attempt: first.Attempt, Hash: first.Hash, Path: target}) || triggers != 1 || len(signs) == 0 || !contains(mainEvents, "opened_actual_code_and_tests") {
					t.Fatalf("absent open-before-refusal: %v %v %d %v %v", offers, writes, triggers, signs, mainEvents)
				}
				fileIs(t, f.root, target, string(edited))
			}
			db, e := pgx.Connect(ctx, f.dsn)
			if e != nil {
				t.Fatal(e)
			}
			defer db.Close(ctx)
			var deliveries, accepts int
			var stat, who, digest string
			if e = db.QueryRow(ctx, `SELECT i.state,coalesce(i.accepted_by,''),coalesce(i.accepted_digest,''),(SELECT count(*) FROM bean_events WHERE run_id=i.run_id AND kind='delivered'),(SELECT count(*) FROM bean_events WHERE run_id=i.run_id AND kind='accepted') FROM bean_issues i WHERE i.run_id=1`).Scan(&stat, &who, &digest, &deliveries, &accepts); e != nil || stat != wantState || who != "" || digest != "" || accepts != 0 || deliveries != wantDelivered {
				t.Fatalf("unexpected history: %s %s %s %d %d %v", stat, who, digest, deliveries, accepts, e)
			}
			record := map[string]any{"mode": mode, "native_main": result.Main, "native_worker": result.Worker, "foreground": result.ForegroundReply, "offers_before_fault": offers, "result_receipts_before_fixture": got, "exact_write_receipts": writes, "upstream_rejections": rejects, "sign_attempt_http": signs, "run_error": runErr.Error(), "journal": result.Events, "delivered": deliveries, "accepted": accepts, "pending_on_worker": wantSaved}
			data, e := json.MarshalIndent(record, "", "  ")
			if e != nil {
				t.Fatal(e)
			}
			dst := os.Getenv("BEAN_QA_EVIDENCE")
			put(t, dst, mode+".json", string(data)+"\n")
			if wantSaved {
				put(t, dst, mode+"-pending.go", string(p.Code))
			}
			t.Logf("%s main=%s worker=%s submitted=%d control_receipts=%v explicit_rejections=%v write_receipts=%v changed_after_open=%d accept_status=%v stored=%v sha=%s bytes=%d PG delivered=%d accepted=%d", mode, result.Main.ID, result.Worker.ID, len(offers), got, rejects, writes, triggers, signs, wantSaved, first.Hash, first.Bytes, deliveries, accepts)
		})
	}
}
