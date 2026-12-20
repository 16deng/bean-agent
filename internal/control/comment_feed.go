package control

import "net/http"

func (h handler) comments(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	return h.store.Comments(r.Context())
}
