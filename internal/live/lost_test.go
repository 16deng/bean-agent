//go:build linux || darwin

package live

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestForegroundExitKeepsRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	worker := newWorkerProgress(ctx)
	terminal := errors.New("terminal closed")
	recovery := errors.New("inspect bean delivery 1 and use bean lost 1 old")
	go func() {
		<-ctx.Done()
		worker.finish(Native{}, recovery)
	}()
	cancel()
	<-worker.done
	both := worker.exitError(terminal)
	if !errors.Is(both, terminal) || !errors.Is(both, recovery) {
		t.Fatal(both)
	}
	if got := worker.exitError(recovery); got != recovery {
		t.Fatal("duplicated previously observed failure", got)
	}
}

// Both control identities are synthetic. The native adapter cannot start
// without its required canary, after the service has recorded start.
func TestLauncherRecordsUncertainStart(t *testing.T) {
	for _, mode := range []string{"granted", "lost start reply", "gateway failed", "mismatched start", "refused", "cannot record loss", "provisional loss", "contradictory loss"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("BEAN_OUTBOX", t.TempDir())
			var starts, holds atomic.Int32
			spec := domain.CodingSpec("main")
			receipt := domain.Delivery{Thread: domain.Thread, Run: 1, Issue: 1, Revision: 1, Attempt: "old", RunState: "running", IssueState: "open", WriteState: "pending", InputHash: domain.Hash(coding.Baseline)}
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/runs/1/claim":
					json.NewEncoder(w).Encode(domain.Work{Run: 1, Attempt: "old", Spec: spec, Input: coding.Baseline, InputHash: receipt.InputHash})
				case "/v1/runs/1/attempts/old/start":
					starts.Add(1)
					if r.Header.Get("Authorization") != "Bearer worker" {
						t.Error("start identity")
					}
					switch mode {
					case "refused":
						http.Error(w, "forbidden", 403)
					case "gateway failed":
						w.WriteHeader(502)
						w.Write([]byte(`{"error":"upstream_reset"}`))
					case "lost start reply":
						panic(http.ErrAbortHandler)
					case "mismatched start":
						w.Write([]byte(`{"run_id":1,"run_state":"running"}`))
					default:
						json.NewEncoder(w).Encode(receipt)
					}
				case "/v1/runs/1/attempts/old/lost":
					holds.Add(1)
					if r.Method != "PUT" || r.Header.Get("Authorization") != "Bearer main" {
						t.Error("loss report identity")
					}
					if mode == "cannot record loss" {
						w.WriteHeader(503)
						return
					}
					d := receipt
					d.RunState = "needs_check"
					b, _ := json.Marshal(d)
					if mode == "provisional loss" {
						w.WriteHeader(202)
					}
					if mode == "contradictory loss" {
						b = []byte(strings.Replace(string(b), "{", `{"run_state":"running",`, 1))
					}
					w.Write(b)
				default:
					t.Error("unexpected work", r.Method, r.URL.Path)
				}
			}))
			defer s.Close()
			addr := strings.TrimPrefix(s.URL, "http://")
			o := Options{
				Main: client.Client{Addr: addr, Token: "main"}, Worker: client.Client{Addr: addr, Token: "worker"},
				Selection: domain.Selection{Revision: 1, Digest: spec.Digest()},
			}
			_, err := execute(t.Context(), o, 1, nil, &journal{}, make(chan struct{}), make(chan struct{}))
			if starts.Load() != 1 || err == nil {
				t.Fatal(starts.Load(), err)
			}
			if mode == "refused" {
				if holds.Load() != 0 {
					t.Fatal("reported an explicit refusal as lost")
				}
				return
			}
			want := "needs_check"
			if mode == "cannot record loss" || mode == "provisional loss" || mode == "contradictory loss" {
				want = "bean lost 1 old"
			}
			if holds.Load() != 1 || !strings.Contains(err.Error(), want) {
				t.Fatal(holds.Load(), err)
			}
		})
	}
}
