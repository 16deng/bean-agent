//go:build linux || darwin

package live

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

// Both control identities are synthetic. The native adapter cannot start
// without its required test directory, after the service has recorded start.
func TestLauncherRecordsUncertainStart(t *testing.T) {
	for _, mode := range []string{"granted", "lost start reply", "mismatched start", "refused", "cannot record loss"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("BEAN_OUTBOX", t.TempDir())
			var starts, holds atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/runs/1/claim":
					json.NewEncoder(w).Encode(domain.Work{Run: 1, Attempt: "old", Spec: domain.CodingSpec("main"), Input: coding.Baseline, InputHash: domain.Hash(coding.Baseline)})
				case "/v1/runs/1/attempts/old/start":
					starts.Add(1)
					if r.Header.Get("Authorization") != "Bearer worker" {
						t.Error("start identity")
					}
					switch mode {
					case "refused":
						w.WriteHeader(409)
						w.Write([]byte(`{"error":"invalid_state"}`))
					case "lost start reply":
						panic(http.ErrAbortHandler)
					case "mismatched start":
						w.Write([]byte(`{"run_id":1,"run_state":"running"}`))
					default:
						json.NewEncoder(w).Encode(domain.Delivery{Run: 1, Attempt: "old", RunState: "running", InputHash: domain.Hash(coding.Baseline)})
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
					w.Write([]byte(`{"run_id":1,"attempt_id":"old","run_state":"needs_check"}`))
				default:
					t.Error("unexpected work", r.Method, r.URL.Path)
				}
			}))
			defer s.Close()
			addr := strings.TrimPrefix(s.URL, "http://")
			o := Options{Main: client.Client{Addr: addr, Token: "main"}, Worker: client.Client{Addr: addr, Token: "worker"}}
			_, err := execute(t.Context(), o, 1, &journal{}, make(chan struct{}), make(chan struct{}))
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
			if mode == "cannot record loss" {
				want = "bean lost 1 old"
			}
			if holds.Load() != 1 || !strings.Contains(err.Error(), want) {
				t.Fatal(holds.Load(), err)
			}
		})
	}
}
