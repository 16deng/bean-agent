package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) registerProjectMarkdown(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/threads/ledger/project-markdown/{alias}", h.auth(201, h.saveProjectMarkdown))
	mux.HandleFunc("GET /v1/threads/ledger/project-markdown/{alias}/{version}/{sha}", h.auth(200, h.readProjectMarkdown))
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
