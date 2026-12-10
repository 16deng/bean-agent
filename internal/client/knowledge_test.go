package client

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestKnowledgeRequiresBoundBytes(t *testing.T) {
	v := domain.KnowledgeRead{Run: 1, Attempt: "a", Text: "�", Hash: domain.Hash([]byte("�"))}
	b, _ := json.Marshal(v.Wire())
	read := func(body string) (domain.KnowledgeRead, error) {
		t.Helper()
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
		defer s.Close()
		c := Client{Addr: strings.TrimPrefix(s.URL, "http://")}
		return c.Knowledge(t.Context(), 1, "a", v.Hash)
	}
	if got, err := read(string(b)); err != nil || got != v {
		t.Fatal(got, err)
	}
	wire := func(content string) string { return strings.Replace(string(b), `"77+9"`, content, 1) }
	old := func(chunk string) string { return strings.Replace(wire(chunk), `"content"`, `"text"`, 1) }
	for _, body := range []string{
		wire(`"d3Jvbmc="`), wire(`"77\n+9"`), wire(`"dB=="`), wire(`[239,191,189]`),
		wire(`"` + base64.StdEncoding.EncodeToString([]byte{0xff}) + `"`), wire("\"\xff\""),
		wire(`"\ud800"`), wire(`"\udc00"`), old("\"\xff\""), old(`"\ud800"`), old(`"\udc00"`),
		strings.Replace(string(b), `"a"`, `"b"`, 1),
		strings.Replace(string(b), "{", `{"run_id":7,`, 1),
	} {
		got, err := read(body)
		if got.Text != "" || err != domain.BadArtifact {
			t.Fatal("returned unverified reference", err)
		}
	}
}
