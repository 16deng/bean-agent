package control

import (
	"encoding/json"
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func requireNativeObserver(actor string) error {
	if actor != "owner" {
		return domain.Denied
	}
	return nil
}

func (h handler) nativeObservationAuthority(_ http.ResponseWriter, _ *http.Request, actor string) (any, error) {
	if err := requireNativeObserver(actor); err != nil {
		return nil, err
	}
	return map[string]bool{"allowed": true}, nil
}

func (h handler) observeNative(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if err := requireNativeObserver(actor); err != nil {
		return nil, err
	}
	var body struct {
		Kind     string          `json:"kind"`
		PID      int             `json:"pid"`
		CLI      string          `json:"cli"`
		ExitCode json.RawMessage `json:"exit_code"`
	}
	if err := input(w, r, &body); err != nil {
		return nil, err
	}
	o := domain.NativeObservation{Kind: body.Kind, PID: body.PID, CLI: body.CLI}
	if body.ExitCode != nil {
		if err := json.Unmarshal(body.ExitCode, &o.ExitCode); err != nil || o.ExitCode == nil {
			return nil, domain.Invalid
		}
	}
	return h.store.ObserveNative(r.Context(), actor, r.PathValue("launch_id"), o)
}

func (h handler) nativeSessions(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	return h.store.NativeSessions(r.Context(), actor)
}

func (h handler) nativeSession(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	return h.store.NativeSession(r.Context(), actor, r.PathValue("launch_id"))
}
