package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestLayerReceiptChecksExactBytesAndScope(t *testing.T) {
	const note = "�\n\n正文\r\n"
	hash := domain.Hash([]byte(note))
	source := domain.KnowledgeRead{Run: 2, Attempt: "trial", Hash: hash, Text: note}
	title, err := source.Layer("title", domain.MaxKnowledgeBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"valid", "run_id", "level", "attempt_id", "knowledge_sha256", "layer_sha256", "bytes", "content", "unpaired", "duplicate"} {
		t.Run(key, func(t *testing.T) {
			fields := title.Wire()
			switch key {
			case "run_id", "bytes":
				fields[key] = 999
			case "level", "attempt_id", "knowledge_sha256", "layer_sha256":
				fields[key] = "other"
			case "content":
				fields[key] = []byte{0xff, '\n'}
			}
			b, _ := json.Marshal(fields)
			body := string(b)
			if key == "unpaired" {
				body = strings.Replace(body, `"77+9Cg=="`, `"\udc00"`, 1)
			}
			if key == "duplicate" {
				body = strings.Replace(body, "{", `{"bytes":4,`, 1)
			}
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
			defer s.Close()
			c := Client{Addr: strings.TrimPrefix(s.URL, "http://")}
			v, err := c.KnowledgeLayer(t.Context(), 2, "trial", hash, "title", title.Bytes)
			if key == "valid" {
				if v != title || err != nil {
					t.Fatal(v, err)
				}
			} else if v != (domain.KnowledgeLayer{}) || err != domain.BadArtifact {
				t.Fatal("returned invalid layer", v, err)
			}
		})
	}
}

func TestLayerRefusesUnknownErrorText(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"unexpected relay explanation"}`))
	}))
	defer s.Close()
	c := Client{Addr: strings.TrimPrefix(s.URL, "http://")}
	v, e := c.KnowledgeLayer(t.Context(), 1, "a", domain.Hash([]byte("note")), "summary", 16)
	if v != (domain.KnowledgeLayer{}) || e != domain.BadArtifact {
		t.Fatal("returned unverified error text", e)
	}
}
