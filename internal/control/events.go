package control

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) events(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	var after int64
	if raw := r.URL.RawQuery; raw != "" {
		query, err := url.ParseQuery(raw)
		values := query["after"]
		// ParseQuery ignores empty components; the endpoint accepts just one parameter.
		if err != nil || len(query) != 1 || len(values) != 1 || strings.Contains(raw, "&") {
			return nil, domain.Invalid
		}
		after, err = domain.ParseEventCursor(values[0])
		if err != nil {
			return nil, err
		}
	}
	return h.store.Events(r.Context(), after)
}
