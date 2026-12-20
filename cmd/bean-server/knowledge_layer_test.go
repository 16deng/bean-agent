//go:build linux || darwin

package main

import (
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestKnowledgeReturnsOnlyTheSelectedLayer(t *testing.T) {
	const title = "# 月界\r\n"
	const summary = "本月首日计入。\r\n次月首日排除。\r\n"
	const full = "\r\n" + title + "\r\n" + summary + "\r\nextra details stay in the full layer\n"
	f := codingProject(t)
	ctx := t.Context()
	sel, p := codePlan(t, f, []byte(full))
	f.call(f.main, "", "delegate", "1", sel.Digest)
	w := client.Client{Addr: f.addr, Token: f.worker}
	var job domain.Work
	if err := w.Value(ctx, "POST", "/v1/runs/1/claim", nil, &job); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Call(ctx, "POST", "/v1/runs/1/start", map[string]string{"sha256": job.InputHash}); err != nil {
		t.Fatal(err)
	}
	hash := p.Spec.KnowledgeHash
	for level, want := range map[string]string{"title": title, "summary": summary, "full": full} {
		v, err := w.KnowledgeLayer(ctx, 1, job.Attempt, hash, level, len(want))
		if err != nil || v.Text != want || v.Bytes != len(want) || v.LayerHash != domain.Hash([]byte(want)) || v.Hash != hash {
			t.Fatal(level, v, err)
		}
		short, err := w.KnowledgeLayer(ctx, 1, job.Attempt, hash, level, len(want)-1)
		if err != domain.KnowledgeBudget || short.Text != "" {
			t.Fatal("limit should reject whole layer", level, err)
		}
	}
	if v, err := w.KnowledgeLayer(ctx, 1, "other", hash, "title", 100); err != domain.Missing || v.Text != "" {
		t.Fatal("out of scope", err)
	}
	path := "/v1/runs/1/attempts/" + job.Attempt + "/knowledge/" + hash + "/layers/full"
	for _, query := range []string{"", "?max_bytes=1&max_bytes=8192", "?max_bytes=-1", "?max_bytes=8193"} {
		if _, err := w.Call(ctx, "GET", path+query, nil); err != domain.Invalid {
			t.Fatal(query, err)
		}
	}
	n := domain.KnowledgeRead{Text: "single line"}
	if v, err := n.Layer("summary", 80); err != domain.Missing || v.Text != "" {
		t.Fatal("missing summary must not expand to full", v, err)
	}
}
