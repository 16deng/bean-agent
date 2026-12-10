package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestArchiveRequiresBoundBytes(t *testing.T) {
	hash := domain.Hash(coding.Baseline)
	b, err := json.Marshal(domain.ArchivedCode{Run: 1, Attempt: "old", Hash: hash, Code: coding.Baseline})
	if err != nil {
		t.Fatal(err)
	}
	valid := string(b)
	for _, body := range []string{
		strings.Replace(valid, `"run_id":1`, `"run_id":2`, 1),
		strings.Replace(valid, `"old"`, `"new"`, 1),
		strings.Replace(valid, hash, domain.Hash(nil), 1),
		strings.Replace(valid, `"source":"`, `"source":"YWFh`, 1),
		strings.Replace(valid, "{", `{"run_id":1,`, 1),
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		c := Client{Addr: strings.TrimPrefix(s.URL, "http://"), Token: "test"}
		got, err := c.ArchivedCode(t.Context(), 1, "old", hash)
		s.Close()
		if got != nil || err != domain.BadArtifact {
			t.Fatal("returned unverified bytes", err)
		}
	}
}
