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

func TestKnowledgeRequiresBoundBytes(t *testing.T) {
	v := domain.KnowledgeRead{Run: 1, Attempt: "a", Text: "three", Hash: domain.Hash([]byte("three"))}
	b, _ := json.Marshal(v)
	for _, body := range []string{
		strings.Replace(string(b), "three", "other", 1),
		strings.Replace(string(b), `"a"`, `"b"`, 1),
		strings.Replace(string(b), "{", `{"run_id":7,`, 1),
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
		c := Client{Addr: strings.TrimPrefix(s.URL, "http://")}
		got, err := c.Knowledge(t.Context(), 1, "a", v.Hash)
		s.Close()
		if got.Text != "" || err != domain.BadArtifact {
			t.Fatal("returned unverified reference", err)
		}
	}
}
