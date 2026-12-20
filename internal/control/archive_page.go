package control

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) archiveVersions(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	id, err := runNumber(r)
	if err != nil {
		return nil, err
	}
	attempt := r.PathValue("attempt")
	if !domain.ValidRequestKey(attempt) {
		return nil, domain.Invalid
	}
	var after string
	if raw := r.URL.RawQuery; raw != "" {
		// ParseQuery ignores empty segments, so reject separators before parsing.
		if strings.Contains(raw, "&") {
			return nil, domain.Invalid
		}
		q, err := url.ParseQuery(raw)
		values := q["after"]
		if err != nil || len(q) != 1 || len(values) != 1 || !domain.ValidDigest(values[0]) {
			return nil, domain.Invalid
		}
		after = values[0]
	}
	return h.store.ArchivedVersions(r.Context(), id, attempt, after)
}
