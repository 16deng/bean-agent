package live

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestWorkerKnowledgeBudget(t *testing.T) {
	const src = "�\r\n\r\n明确规则\r\n\r\nextra details"
	n := domain.KnowledgeRead{Run: 1, Attempt: "trial", Hash: domain.Hash([]byte(src)), Text: src}
	summary, _ := n.Layer("summary", domain.MaxKnowledgeBytes)
	var forged atomic.Bool
	var relayError atomic.Bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const pre = "/v1/runs/1/attempts/trial/knowledge/"
		base := pre + n.Hash + "/layers/"
		if !strings.HasPrefix(r.URL.Path, base) || r.Header.Get("Authorization") != "Bearer worker" {
			t.Error("unexpected scope or unlayered request")
			w.WriteHeader(404)
			return
		}
		if relayError.Load() {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unverified relay explanation"})
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("max_bytes"))
		v, e := n.Layer(strings.TrimPrefix(r.URL.Path, base), limit)
		if e != nil {
			w.WriteHeader(409)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": e.Error()})
			return
		}
		if forged.Load() {
			v.Text, v.LayerHash, v.Bytes = "other", domain.Hash([]byte("other")), 5
		}
		_ = json.NewEncoder(w).Encode(v.Wire())
	}))
	defer s.Close()
	c := client.Client{Addr: strings.TrimPrefix(s.URL, "http://"), Token: "worker"}
	k, err := prepareKnowledge(src, n.Hash, strconv.Itoa(2*summary.Bytes))
	if err != nil {
		t.Fatal(err)
	}
	read := func(level string) (domain.KnowledgeLayer, error) { return k.read(t.Context(), c, 1, "trial", level) }
	if v, err := read("full"); err != domain.KnowledgeBudget || v.Text != "" {
		t.Fatal("full should exceed budget", v, err)
	}
	relayError.Store(true)
	if v, err := read("summary"); err != domain.BadArtifact || v.Text != "" {
		t.Fatal("unexpected text in tool error", v, err)
	}
	relayError.Store(false)
	forged.Store(true)
	if v, err := read("summary"); err != domain.BadArtifact || v.Text != "" {
		t.Fatal("incorrect but self-consistent partial layer", v, err)
	}
	forged.Store(false)
	var ok atomic.Int32
	var g sync.WaitGroup
	for range 8 {
		g.Go(func() {
			v, err := read("summary")
			switch {
			case err == nil && v == summary:
				ok.Add(1)
			case err == domain.KnowledgeBudget && v.Text == "":
			default:
				t.Error("unexpected response", v, err)
			}
		})
	}
	g.Wait()
	if ok.Load() != 2 || k.remaining != 0 {
		t.Fatal("failed reads must not consume budget and repeats must stay within it", ok.Load(), k.remaining)
	}
}

func TestPrepareKnowledge(t *testing.T) {
	const text = "�"
	hash := domain.Hash([]byte(text))
	for _, s := range []string{"-1", "8193", "abc", " 8"} {
		if _, err := prepareKnowledge(text, hash, s); err != domain.Invalid {
			t.Fatal(s, err)
		}
	}
	for _, s := range []string{"", "0", "8192"} {
		k, e := prepareKnowledge(text, hash, s)
		if e != nil || (s == "0") != (k.remaining == 0) {
			t.Fatal(s, e)
		}
	}
	if _, err := prepareKnowledge("changed", hash, "0"); err != domain.BadArtifact {
		t.Fatal(err)
	}
	if k, err := prepareKnowledge("", "", "ignored"); err != nil || k != nil {
		t.Fatal(k, err)
	}
}
