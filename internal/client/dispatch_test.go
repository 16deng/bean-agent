package client

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestDispatchStopsWithoutLegacyFallback(t *testing.T) {
	receipt := func(hash string) string {
		return fmt.Sprintf(`{"thread_id":"ledger","run_id":1,"issue_id":1,"revision":1,"run_state":"queued","issue_state":"open","write_state":"pending","input_sha256":%q}`, hash)
	}
	bad := receipt(strings.Repeat("g", 64))
	good := receipt(domain.Hash(nil))
	for _, tc := range []struct {
		name   string
		status int
		bodies []string
		wantOK bool
	}{
		{"old service", 404, []string{"page not found"}, false},
		{"conflict", 409, []string{`{"error":"idempotency_conflict"}`}, false},
		{"incomplete", 200, []string{`{"run_id":1}`, `{}`}, false},
		{"both digests invalid", 200, []string{bad, receipt(strings.ToUpper(domain.Hash(nil)))}, false},
		{"valid second digest", 200, []string{bad, good}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := int(calls.Add(1))
				if r.Method != "PUT" || r.URL.Path != "/v1/threads/ledger/run-requests/fix" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
				if n <= len(tc.bodies) {
					fmt.Fprint(w, tc.bodies[n-1])
				}
			}))
			defer s.Close()
			c := Client{Addr: strings.TrimPrefix(s.URL, "http://"), Token: "fixture"}
			d, err := c.Dispatch(t.Context(), "fix", domain.Selection{Revision: 1, Digest: domain.Hash(nil)})
			if (err == nil) != tc.wantOK || int(calls.Load()) != len(tc.bodies) || (tc.wantOK && d.InputHash != domain.Hash(nil)) {
				t.Fatal(err, calls.Load())
			}
		})
	}
}
