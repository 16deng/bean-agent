package control

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) exportProjectMarkdown(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	selected, err := projectMarkdownTransferSelection(r)
	if err != nil {
		return nil, err
	}
	var span *domain.ProjectMarkdownSpan
	if r.URL.RawQuery != "" {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 2 || len(q["start"]) != 1 || len(q["end"]) != 1 {
			return nil, domain.Invalid
		}
		start, startErr := strconv.Atoi(q.Get("start"))
		end, endErr := strconv.Atoi(q.Get("end"))
		span = &domain.ProjectMarkdownSpan{Start: start, End: end}
		if startErr != nil || endErr != nil || span.Validate() != nil {
			return nil, domain.Invalid
		}
	}
	return h.store.ExportProjectMarkdown(r.Context(), actor, h.host, selected, span)
}

func (h handler) importProjectMarkdown(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var req domain.ProjectMarkdownImport
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	return h.store.ImportProjectMarkdown(r.Context(), actor, h.host, r.PathValue("alias"), req)
}

func (h handler) projectMarkdownImportOrigin(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	selected, err := projectMarkdownTransferSelection(r)
	if err != nil {
		return nil, err
	}
	return h.store.ProjectMarkdownImportOrigin(r.Context(), actor, h.host, selected)
}

func projectMarkdownTransferSelection(r *http.Request) (domain.ProjectMarkdownReceipt, error) {
	version, err := postgres.Revision(r.PathValue("version"))
	selected := domain.ProjectMarkdownReceipt{Alias: r.PathValue("alias"), Version: version, Digest: r.PathValue("sha")}
	if err != nil || selected.Validate() != nil {
		return domain.ProjectMarkdownReceipt{}, domain.Invalid
	}
	return selected, nil
}
