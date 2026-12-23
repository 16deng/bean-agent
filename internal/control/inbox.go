package control

import (
	"net/http"
	"strconv"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
)

func nowUTC() time.Time { return time.Now().UTC() }

func (h handler) registerInbox(mux *http.ServeMux) {
	mux.HandleFunc("POST /v2/projects/{project_id}/inbox", h.auth(http.StatusOK, h.createInboxItem))
	mux.HandleFunc("GET /v2/projects/{project_id}/inbox", h.auth(http.StatusOK, h.listInboxItems))
	mux.HandleFunc("POST /v2/projects/{project_id}/inbox/wake", h.auth(http.StatusOK, h.wakeInboxItems))
	mux.HandleFunc("POST /v2/projects/{project_id}/inbox/{item_id}/snooze", h.auth(http.StatusOK, h.snoozeInboxItem))
	mux.HandleFunc("POST /v2/projects/{project_id}/inbox/{item_id}/resolve", h.auth(http.StatusOK, h.resolveInboxItem))
}

func parseInboxItemID(raw string) (int64, error) {
	if raw == "" {
		return 0, domain.Invalid
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, domain.Invalid
		}
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != raw {
		return 0, domain.Invalid
	}
	return id, nil
}

func (h handler) createInboxItem(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	var req domain.InboxCreateRequest
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	item, created, err := h.store.CreateInboxItem(r.Context(), actor, r.PathValue("project_id"), req, nowUTC())
	if err != nil {
		return nil, err
	}
	return domain.InboxCreateResult{Created: created, Item: item}, nil
}

func (h handler) listInboxItems(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	return h.store.ListInboxItems(r.Context(), actor, r.PathValue("project_id"), nowUTC(), domain.MaxInboxListItems)
}

func (h handler) snoozeInboxItem(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	id, err := parseInboxItemID(r.PathValue("item_id"))
	if err != nil {
		return nil, err
	}
	var req domain.InboxSnoozeRequest
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	return h.store.SnoozeInboxItem(r.Context(), actor, r.PathValue("project_id"), id, req, nowUTC())
}

func (h handler) resolveInboxItem(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	id, err := parseInboxItemID(r.PathValue("item_id"))
	if err != nil {
		return nil, err
	}
	var req domain.InboxResolveRequest
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	return h.store.ResolveInboxItem(r.Context(), actor, r.PathValue("project_id"), id, req, nowUTC())
}

func (h handler) wakeInboxItems(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	var req domain.InboxWakeRequest
	if err := input(w, r, &req); err != nil {
		return nil, err
	}
	return h.store.WakeInboxForIssue(r.Context(), actor, r.PathValue("project_id"), req, nowUTC())
}
