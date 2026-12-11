package control

import (
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
	"net/http"
	"net/url"
	"strconv"
)

func runNumber(r *http.Request) (int, error) { return postgres.Revision(r.PathValue("run")) }
func (h handler) retry(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	var b struct {
		Hash     string `json:"sha256"`
		Evidence string `json:"stopped_evidence"`
	}
	if e = input(w, r, &b); e != nil {
		return nil, e
	}
	return h.store.CheckRetry(r.Context(), id, r.PathValue("attempt"), b.Hash, b.Evidence, actor, h.host)
}
func (h handler) knowledge(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	v, err := h.store.Knowledge(r.Context(), id, r.PathValue("attempt"), r.PathValue("hash"))
	if err != nil {
		return nil, err
	}
	return v.Wire(), nil
}
func (h handler) knowledgeLayer(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	id, err := runNumber(r)
	if err != nil {
		return nil, err
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	level := r.PathValue("level")
	if err != nil || len(q) != 1 || len(q["max_bytes"]) != 1 || !domain.ValidKnowledgeLevel(level) {
		return nil, domain.Invalid
	}
	limit, err := strconv.Atoi(q.Get("max_bytes"))
	if err != nil || limit < 0 || limit > domain.MaxKnowledgeBytes {
		return nil, domain.Invalid
	}
	n, err := h.store.Knowledge(r.Context(), id, r.PathValue("attempt"), r.PathValue("hash"))
	if err != nil {
		return nil, err
	}
	v, err := n.Layer(level, limit)
	if err != nil {
		return nil, err
	}
	return v.Wire(), nil
}
func (h handler) inbox(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	ids, e := h.store.Inbox(r.Context())
	return map[string]any{"thread_id": domain.Thread, "run_ids": ids}, e
}
func (h handler) inspect(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	return h.store.Inspect(r.Context(), id, h.host)
}
func (h handler) archivedCode(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	return h.store.ArchivedCode(r.Context(), id, r.PathValue("attempt"), r.PathValue("hash"))
}
func (h handler) claim(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	return h.store.Claim(r.Context(), id, r.PathValue("attempt"), h.host)
}
func hashBody(w http.ResponseWriter, r *http.Request) (string, error) {
	var b struct {
		Hash string `json:"sha256"`
	}
	if e := input(w, r, &b); e != nil || !domain.ValidDigest(b.Hash) {
		return "", domain.Invalid
	}
	return b.Hash, nil
}
func (h handler) start(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	hash, e := hashBody(w, r)
	if e != nil {
		return nil, e
	}
	return h.store.Start(r.Context(), id, hash, r.PathValue("attempt"), h.host)
}
func (h handler) complete(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	var b struct {
		Candidate []byte `json:"candidate"`
	}
	if e = input(w, r, &b); e != nil {
		return nil, e
	}
	return h.store.Complete(r.Context(), id, b.Candidate)
}
func (h handler) result(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	var b struct {
		Hash      string `json:"sha256"`
		Candidate []byte `json:"candidate"`
	}
	if e = input(w, r, &b); e != nil {
		return nil, e
	}
	return h.store.Result(r.Context(), id, r.PathValue("attempt"), b.Hash, b.Candidate)
}
func (h handler) publish(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	return h.store.Publish(r.Context(), id, h.host)
}
func (h handler) publishResult(w http.ResponseWriter, r *http.Request, _ string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	hash, e := hashBody(w, r)
	if e != nil {
		return nil, e
	}
	return h.store.PublishResult(r.Context(), id, h.host, r.PathValue("attempt"), hash)
}
func (h handler) accept(w http.ResponseWriter, r *http.Request, a string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	hash, e := hashBody(w, r)
	if e != nil {
		return nil, e
	}
	return h.store.Accept(r.Context(), id, hash, a, h.host)
}
func (h handler) lost(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	return h.store.Lost(r.Context(), id, r.PathValue("attempt"), actor)
}
