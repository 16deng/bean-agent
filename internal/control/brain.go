package control

import (
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) registerBrain(mux *http.ServeMux) {
	mux.HandleFunc("GET /v2/projects/{project_id}/brain", h.auth(http.StatusOK, h.getBrain))
	mux.HandleFunc("PUT /v2/projects/{project_id}/brain", h.auth(http.StatusOK, h.putBrain))
}

func (h handler) getBrain(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	return h.store.GetBrain(r.Context(), r.PathValue("project_id"))
}

func parseBrainIfMatch(r *http.Request) (int, error) {
	values := r.Header.Values("If-Match")
	if len(values) != 1 {
		return 0, domain.Invalid
	}
	raw := strings.TrimSpace(values[0])
	raw = strings.TrimPrefix(raw, "W/")
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		raw = raw[1 : len(raw)-1]
	}
	if raw == "" {
		return 0, domain.Invalid
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, domain.Invalid
		}
	}
	n, err := strconv.Atoi(raw)
	if err != nil || strconv.Itoa(n) != raw || n < 0 || n > math.MaxInt32 {
		return 0, domain.Invalid
	}
	return n, nil
}

func (h handler) putBrain(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	expected, err := parseBrainIfMatch(r)
	if err != nil {
		return nil, err
	}
	var write domain.BrainSyncWrite
	if err := limitedInput(w, r, &write, domain.MaxBrainSyncPayloadBytes*8+4096); err != nil {
		return nil, err
	}
	if write.Validate() != nil {
		return nil, domain.Invalid
	}
	return h.store.PutBrain(r.Context(), actor, r.PathValue("project_id"), expected, write)
}
