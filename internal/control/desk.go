package control

import "net/http"

func (h handler) pendingDesk(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	return h.store.PendingDesk(r.Context(), actor)
}
