package control

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) events(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	after, err := afterCursor(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	return h.store.Events(r.Context(), after)
}

func afterCursor(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	query, err := url.ParseQuery(raw)
	values := query["after"]
	// ParseQuery ignores empty components. Accept exactly one parameter.
	if err != nil || len(query) != 1 || len(values) != 1 || strings.Contains(raw, "&") {
		return 0, domain.Invalid
	}
	return domain.ParseEventCursor(values[0])
}
