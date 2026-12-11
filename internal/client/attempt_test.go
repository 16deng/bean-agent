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

func TestClaimMustIdentifyTheReservedWork(t *testing.T) {
	code := []byte("selected source")
	w := domain.Work{Run: 1, Attempt: "next", Spec: domain.CodingSpec("main"), Input: code, InputHash: domain.Hash(code)}
	b, _ := json.Marshal(w)
	for _, tc := range []struct {
		status int
		body   string
		ok     bool
	}{
		{200, string(b), true}, {202, string(b), false},
		{200, strings.Replace(string(b), `"attempt_id":"next"`, `"attempt_id":"old"`, 1), false},
		{200, strings.Replace(string(b), `"path":`, `"path":"other","path":`, 1), false},
		{200, strings.Replace(string(b), w.InputHash, domain.Hash(nil), 1), false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/v1/runs/1/attempts/next/claim" {
				t.Error("wrong reservation", r.Method, r.URL.Path)
			}
			rw.WriteHeader(tc.status)
			fmt.Fprint(rw, tc.body)
		}))
		c := Client{Addr: strings.TrimPrefix(s.URL, "http://")}
		_, err := c.ClaimReserved(t.Context(), 1, "next")
		s.Close()
		if (err == nil) != tc.ok {
			t.Fatal("received a false grant", err)
		}
	}
}
