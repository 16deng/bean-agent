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
	preSigned := strings.TrimSuffix(good, "}") + `,"accepted_by":"main","accepted_sha256":"` + domain.Hash(nil) + `"}`
	extra := func(field string) string { return strings.TrimSuffix(good, "}") + "," + field + "}" }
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
		{"contradictory", 200, []string{preSigned, preSigned}, false},
		{"corrected receipt", 200, []string{preSigned, good}, true},
		{"wrong success status", 201, []string{good, good}, false},
		{"raw candidate", 200, []string{extra(`"candidate":"eA=="`), good}, true},
		{"actual file", 200, []string{extra(`"actual_file":"eA=="`), good}, true},
		{"duplicate run id", 200, []string{extra(`"run_id":1`), good}, true},
		{"trailing object", 200, []string{good + "{}", good}, true},
		{"oversized prefix", 200, []string{good + strings.Repeat(" ", maxReply-len(good)) + "!", good}, true},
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

func TestTruncatedRejectionIsFinal(t *testing.T) {
	for _, status := range []int{404, 409} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Length", "90")
				w.WriteHeader(status)
				fmt.Fprint(w, "{")
			}))
			defer s.Close()
			c := Client{Addr: strings.TrimPrefix(s.URL, "http://"), Token: "fixture"}
			_, err := c.Dispatch(t.Context(), "fix", domain.Selection{Revision: 1, Digest: domain.Hash(nil)})
			if err == nil || !strings.Contains(err.Error(), fmt.Sprint(status)) || calls.Load() != 1 {
				t.Fatal(status, err, calls.Load())
			}
		})
	}
}
