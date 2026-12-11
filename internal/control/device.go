package control

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// Decode only the exact spelling of each permitted field, once, with no nulls.
// Callers check required fields separately; ttl_seconds is optional.
func pairingInput(w http.ResponseWriter, r *http.Request, fields map[string]any) error {
	if r.URL.ForceQuery || r.URL.RawQuery != "" {
		return domain.Invalid
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if err != nil || !utf8.Valid(b) {
		return domain.Invalid
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if v, err := d.Token(); err != nil || v != json.Delim('{') {
		return domain.Invalid
	}
	for d.More() {
		v, err := d.Token()
		key, ok := v.(string)
		dst := fields[key]
		var raw json.RawMessage
		if err != nil || !ok || dst == nil || d.Decode(&raw) != nil || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, dst) != nil {
			return domain.Invalid
		}
		delete(fields, key)
	}
	if v, err := d.Token(); err != nil || v != json.Delim('}') {
		return domain.Invalid
	}
	if _, err := d.Token(); err != io.EOF {
		return domain.Invalid
	}
	return nil
}

func (h handler) pairDevice(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	var device string
	var ttl int
	if err := pairingInput(w, r, map[string]any{"device": &device, "ttl_seconds": &ttl}); err != nil {
		return nil, err
	}
	return h.store.PairCode(r.Context(), actor, device, ttl)
}

func (h handler) redeemDevice(w http.ResponseWriter, r *http.Request) {
	var code string
	fields := map[string]any{"code": &code}
	if err := pairingInput(w, r, fields); err != nil || len(fields) != 0 {
		jsonReply(w, 400, map[string]string{"error": string(domain.Invalid)})
		return
	}
	v, err := h.store.Redeem(r.Context(), code)
	switch err {
	case nil:
		jsonReply(w, 201, v)
	case domain.InvalidPairing:
		jsonReply(w, 401, map[string]string{"error": string(domain.InvalidPairing)})
	default:
		jsonReply(w, 501, map[string]string{"error": string(domain.Unavailable)})
	}
}

func (h handler) revokeDevice(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	if r.URL.ForceQuery || r.URL.RawQuery != "" {
		return nil, domain.Invalid
	}
	if n, err := io.Copy(io.Discard, io.LimitReader(r.Body, 1)); err != nil || n != 0 {
		return nil, domain.Invalid
	}
	if err := h.store.RevokeDevice(r.Context(), actor, r.PathValue("id")); err != nil {
		return nil, err
	}
	return map[string]bool{"revoked": true}, nil
}
