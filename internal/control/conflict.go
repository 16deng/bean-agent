package control

import (
	"github.com/16deng/bean-agent/internal/domain"
	"net/http"
)

func (h handler) conflicts(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	rows, e := h.store.Conflicts(r.Context(), id)
	return map[string]any{"thread_id": domain.Thread, "run_id": id, "conflicts": rows}, e
}
func (h handler) conflict(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	id, e := runNumber(r)
	if e != nil {
		return nil, e
	}
	attempt, sha := r.PathValue("attempt"), r.PathValue("sha")
	if !domain.ValidRequestKey(attempt) || !domain.ValidDigest(sha) {
		return nil, domain.Invalid
	}
	if attempt == "-" {
		attempt = ""
	}
	return h.store.Conflict(r.Context(), id, attempt, sha)
}
