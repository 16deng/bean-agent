package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestDistinguishStartGrantFromUnknown(t *testing.T) {
	hash := domain.Hash([]byte("package ledger\n"))
	d := domain.Delivery{Thread: domain.Thread, Run: 1, Issue: 1, Revision: 1, Attempt: "a", RunState: "running", IssueState: "open", WriteState: "pending", InputHash: hash}
	b, _ := json.Marshal(d)
	for _, tc := range []struct {
		status         int
		body           string
		grant, refused bool
	}{
		{200, string(b), true, false}, {202, string(b), false, false}, {502, `{"error":"upstream_reset"}`, false, false}, {403, "forbidden", false, true},
		{200, strings.Replace(string(b), "{", `{"run_state":"preparing",`, 1), false, false}, {200, strings.Replace(string(b), hash, domain.Hash(nil), 1), false, false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }))
		c := Client{Addr: strings.TrimPrefix(s.URL, "http://")}
		refused, err := c.StartWork(t.Context(), 1, "a", hash)
		s.Close()
		if (err == nil) != tc.grant || refused != tc.refused {
			t.Fatal(tc, err, refused)
		}
	}
}
