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
	for _, tc := range []struct {
		status, calls int
		body          string
	}{
		{404, 1, "page not found"}, {409, 1, `{"error":"idempotency_conflict"}`},
		{200, 2, `{"run_id":1}`},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "PUT" || r.URL.Path != "/v1/threads/ledger/run-requests/fix" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer s.Close()
			c := Client{Addr: strings.TrimPrefix(s.URL, "http://"), Token: "fixture"}
			if _, err := c.Dispatch(t.Context(), "fix", domain.Selection{Revision: 1, Digest: domain.Hash(nil)}); err == nil || int(calls.Load()) != tc.calls {
				t.Fatal(err, calls.Load())
			}
		})
	}
}
