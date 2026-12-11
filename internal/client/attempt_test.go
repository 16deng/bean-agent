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

func TestDeviceStartVerifiesExactReceipt(t *testing.T) {
	hash := domain.Hash([]byte("selected input"))
	want := domain.Delivery{Thread: domain.Thread, Run: 1, Issue: 2, Revision: 3, Attempt: "a", RunState: "running", IssueState: "open", WriteState: "pending", InputHash: hash}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body string
		ok   bool
	}{
		{"exact", string(raw), true},
		{"repeated attempt", strings.Replace(string(raw), `{`, `{"attempt_id":"other",`, 1), false},
		{"wrong field case", strings.Replace(string(raw), `"run_state"`, `"RUN_STATE"`, 1), false},
		{"missing write state", strings.TrimSuffix(string(raw), `,"write_state":"pending"}`) + `}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ticket := domain.Hash([]byte("test ticket"))
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/runs/1/attempts/a/start" || r.Header.Get("Authorization") != "Device "+ticket {
					t.Error("unexpected device request")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				fmt.Fprint(w, tc.body)
			}))
			defer s.Close()
			d, err := NewDeviceClient(s.URL, ticket)
			if err != nil {
				t.Fatal(err)
			}
			got, err := d.Start(t.Context(), 1, "a", hash)
			if tc.ok {
				if err != nil || got != want {
					t.Fatalf("valid receipt: %+v %v", got, err)
				}
			} else if err != invalidReply || got != (domain.Delivery{}) {
				t.Fatalf("malformed receipt: %+v %v", got, err)
			}
		})
	}
}

func TestClaimMustIdentifyTheReservedWork(t *testing.T) {
	code := []byte("selected source")
	w := domain.Work{Run: 1, Attempt: "next", Spec: domain.CodingSpec("main"), Input: code, InputHash: domain.Hash(code)}
	b, _ := json.Marshal(w)
	pinned := w
	pinned.Spec.KnowledgeHash = domain.Hash([]byte("approved note"))
	pinned.KnowledgeSource = &domain.ProjectMarkdownReceipt{Alias: "guide", Version: 1, Digest: pinned.Spec.KnowledgeHash}
	note, _ := json.Marshal(pinned)
	pinned.Spec.Reviewer = "owner"
	reviewed, _ := json.Marshal(pinned)
	for _, tc := range []struct {
		status int
		body   string
		ok     bool
	}{
		{200, string(b), true}, {202, string(b), false},
		{200, strings.Replace(string(b), `"attempt_id":"next"`, `"attempt_id":"old"`, 1), false},
		{200, strings.Replace(string(b), `"path":`, `"path":"other","path":`, 1), false},
		{200, strings.Replace(string(b), w.InputHash, domain.Hash(nil), 1), false},
		{200, string(note), true}, {200, string(reviewed), true},
		{200, strings.Replace(string(note), `"knowledge_source":{`, `"knowledge_source":null,"knowledge_source":{`, 1), false},
		{200, strings.Replace(string(note), `"version":1`, `"version":0`, 1), false},
		{200, strings.Replace(string(note), `"knowledge_sha256":"`+pinned.Spec.KnowledgeHash, `"knowledge_sha256":"`+domain.Hash(nil), 1), false},
		{200, strings.Replace(string(reviewed), `"reviewer":"owner"`, `"reviewer":null`, 1), false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/v1/runs/1/attempts/next/claim" {
				t.Error("wrong reservation", r.Method, r.URL.Path)
			}
			rw.WriteHeader(tc.status)
			fmt.Fprint(rw, tc.body)
		}))
		c := Client{Addr: strings.TrimPrefix(s.URL, "http://")}
		got, err := c.ClaimReserved(t.Context(), 1, "next")
		s.Close()
		if (err == nil) != tc.ok {
			t.Fatal("received a false grant", err)
		}
		if tc.ok && strings.Contains(tc.body, `"knowledge_source"`) && (got.KnowledgeSource == nil || *got.KnowledgeSource != *pinned.KnowledgeSource) {
			t.Fatal("claim lost the project note receipt", got.KnowledgeSource)
		}
	}
}
