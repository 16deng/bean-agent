package control

import (
	"net/http"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) registerWorkNotes(mux *http.ServeMux) {
	mux.HandleFunc("PUT /v1/runs/{run}/attempts/{attempt}/work-notes/{key}", h.route(http.StatusOK, true, h.appendWorkNote))
	mux.HandleFunc("GET /v1/threads/ledger/issues/{issue}/work-notes", h.auth(http.StatusOK, h.listWorkNotes))
	mux.HandleFunc("GET /v1/threads/ledger/issues/{issue}/work-notes/{note}/{sha}", h.auth(http.StatusOK, h.readWorkNote))
}

func (h handler) appendWorkNote(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return nil, domain.Denied
	}
	run, err := runNumber(r)
	if err != nil {
		return nil, err
	}
	var in domain.WorkNoteInput
	if err := input(w, r, &in); err != nil {
		return nil, err
	}
	return h.store.AppendWorkNote(r.Context(), actor, h.host, run, r.PathValue("attempt"), r.PathValue("key"), in)
}

func (h handler) listWorkNotes(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	issue, err := postgres.Revision(r.PathValue("issue"))
	if err != nil {
		return nil, err
	}
	after, err := afterCursor(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	return h.store.ListWorkNotes(r.Context(), actor, h.host, issue, after)
}

func (h handler) readWorkNote(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	issue, err := postgres.Revision(r.PathValue("issue"))
	if err != nil {
		return nil, err
	}
	id, err := domain.ParseEventCursor(r.PathValue("note"))
	if err != nil {
		return nil, err
	}
	return h.store.ReadWorkNote(r.Context(), actor, h.host, issue, id, r.PathValue("sha"))
}
