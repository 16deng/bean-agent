package control

import (
	"net/http"
	"net/url"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) registerProjectMarkdown(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/threads/ledger/project-markdown", h.auth(200, h.searchProjectMarkdown))
	mux.HandleFunc("POST /v1/threads/ledger/project-markdown/{alias}", h.auth(201, h.saveProjectMarkdown))
	mux.HandleFunc("POST /v1/threads/ledger/project-markdown/{alias}/curate", h.auth(201, h.curateProjectMarkdown))
	mux.HandleFunc("POST /v1/threads/ledger/project-markdown/{alias}/curate-many", h.auth(201, h.curateProjectMarkdownMany))
	mux.HandleFunc("POST /v1/threads/ledger/project-markdown/curation/prepare", h.auth(200, h.prepareProjectMarkdown))
	mux.HandleFunc("POST /v1/threads/ledger/project-markdown/{alias}/import", h.auth(201, h.importProjectMarkdown))
	mux.HandleFunc("GET /v1/threads/ledger/project-markdown/{alias}/{version}/{sha}", h.auth(200, h.readProjectMarkdown))
	mux.HandleFunc("GET /v1/threads/ledger/project-markdown/{alias}/{version}/{sha}/export", h.auth(200, h.exportProjectMarkdown))
	mux.HandleFunc("GET /v1/threads/ledger/project-markdown/{alias}/{version}/{sha}/origin", h.auth(200, h.projectMarkdownImportOrigin))
	mux.HandleFunc("GET /v1/threads/ledger/project-markdown/{alias}/{version}/{sha}/source", h.auth(200, h.projectMarkdownProvenance))
	mux.HandleFunc("GET /v1/threads/ledger/project-markdown/{alias}/{version}/{sha}/sources", h.auth(200, h.projectMarkdownSources))
	mux.HandleFunc("GET /v1/threads/ledger/project-markdown/{alias}/history", h.auth(200, h.projectMarkdownHistory))
	mux.HandleFunc("POST /v1/threads/ledger/project-markdown/{alias}/{version}/{sha}/draft", h.auth(201, h.draftProjectMarkdown))
	mux.HandleFunc("POST /v1/plans/ledger/knowledge-pair", h.auth(201, h.draftKnowledgePair))
	mux.HandleFunc("POST /v1/runs/{run}/attempts/{attempt}/knowledge-manifest/{alias}/{version}/{sha}/layers/{level}", h.route(200, true, h.readManifestLayer))
}

func (h handler) draftKnowledgePair(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	var req domain.KnowledgePairDraft
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	return h.store.DraftKnowledgePair(r.Context(), actor, h.host, req)
}

func (h handler) readManifestLayer(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	run, err := runNumber(r)
	if err != nil {
		return nil, err
	}
	version, err := postgres.Revision(r.PathValue("version"))
	if err != nil || r.URL.RawQuery != "" {
		return nil, domain.Invalid
	}
	source := domain.ProjectMarkdownReceipt{Alias: r.PathValue("alias"), Version: version, Digest: r.PathValue("sha")}
	layer, err := h.store.ReadManifestLayer(r.Context(), h.host, run, r.PathValue("attempt"), source, r.PathValue("level"))
	if err != nil {
		return nil, err
	}
	return layer.Wire(), nil
}

func (h handler) searchProjectMarkdown(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, domain.Invalid
	}
	for field, values := range q {
		if (field != "query" && field != "after") || len(values) != 1 {
			return nil, domain.Invalid
		}
	}
	req := domain.ProjectMarkdownSearch{Query: q.Get("query"), After: q.Get("after")}
	return h.store.SearchProjectMarkdown(r.Context(), actor, h.host, req)
}

func (h handler) projectMarkdownHistory(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var before int
	if r.URL.RawQuery != "" {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 1 || len(q["before"]) != 1 {
			return nil, domain.Invalid
		}
		before, err = postgres.Revision(q.Get("before"))
		if err != nil {
			return nil, err
		}
	}
	return h.store.ProjectMarkdownHistory(r.Context(), actor, h.host, r.PathValue("alias"), before)
}

func (h handler) draftProjectMarkdown(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	version, err := postgres.Revision(r.PathValue("version"))
	if err != nil {
		return nil, err
	}
	var req struct {
		Acceptor string `json:"acceptor"`
		Reviewer string `json:"reviewer,omitempty"`
	}
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	selected := domain.ProjectMarkdownReceipt{Alias: r.PathValue("alias"), Version: version, Digest: r.PathValue("sha")}
	return h.store.DraftProjectMarkdown(r.Context(), actor, h.host, selected, req.Acceptor, req.Reviewer)
}

func (h handler) saveProjectMarkdown(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var req domain.ProjectMarkdownSave
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	return h.store.SaveProjectMarkdown(r.Context(), actor, h.host, r.PathValue("alias"), req)
}

func (h handler) curateProjectMarkdown(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var req domain.ProjectMarkdownCuration
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	return h.store.CurateProjectMarkdown(r.Context(), actor, h.host, r.PathValue("alias"), req)
}

func (h handler) curateProjectMarkdownMany(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var req domain.ProjectMarkdownMultiCuration
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	return h.store.CurateProjectMarkdownMany(r.Context(), actor, h.host, r.PathValue("alias"), req)
}

func (h handler) prepareProjectMarkdown(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	var req domain.ProjectMarkdownPreparation
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	return h.store.PrepareProjectMarkdown(r.Context(), actor, h.host, req)
}

func (h handler) projectMarkdownProvenance(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	version, err := postgres.Revision(r.PathValue("version"))
	if err != nil {
		return nil, err
	}
	return h.store.ProjectMarkdownProvenance(r.Context(), actor, h.host, domain.ProjectMarkdownReceipt{
		Alias: r.PathValue("alias"), Version: version, Digest: r.PathValue("sha"),
	})
}

func (h handler) projectMarkdownSources(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	version, err := postgres.Revision(r.PathValue("version"))
	if err != nil {
		return nil, err
	}
	return h.store.ProjectMarkdownSources(r.Context(), actor, h.host, domain.ProjectMarkdownReceipt{
		Alias: r.PathValue("alias"), Version: version, Digest: r.PathValue("sha"),
	})
}

func (h handler) readProjectMarkdown(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	version, err := postgres.Revision(r.PathValue("version"))
	if err != nil {
		return nil, err
	}
	return h.store.ReadProjectMarkdown(r.Context(), actor, h.host, domain.ProjectMarkdownReceipt{
		Alias: r.PathValue("alias"), Version: version, Digest: r.PathValue("sha"),
	})
}
