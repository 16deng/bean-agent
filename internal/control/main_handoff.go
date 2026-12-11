package control

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) authenticate(r *http.Request) (role string, request *http.Request, err error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return "", r, nil
	}

	sum := sha256.Sum256([]byte(token))
	if key, ok := h.keys["owner"]; ok && subtle.ConstantTimeCompare(sum[:], key[:]) == 1 {
		return "owner", r, nil
	}
	if key, ok := h.keys["worker"]; ok && subtle.ConstantTimeCompare(sum[:], key[:]) == 1 {
		return "worker", r, nil
	}

	presented := hex.EncodeToString(sum[:])
	bootstrap := h.bootstrapDigest()

	_, active, err := h.store.Main(r.Context(), bootstrap)
	if err != nil {
		return "", r, err
	}
	if subtle.ConstantTimeCompare([]byte(presented), []byte(active)) == 1 {
		return "main", r.WithContext(postgres.WithMainCredential(r.Context(), presented, bootstrap)), nil
	}
	return "", r, nil
}

func (h handler) mainStatus(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	current, _, err := h.store.Main(r.Context(), h.bootstrapDigest())
	return current, err
}

func (h handler) handoff(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}

	var change domain.MainHandoff
	if err := input(w, r, &change); err != nil {
		return nil, err
	}
	if !domain.ValidDigest(change.Digest) {
		return nil, domain.Invalid
	}

	for role, key := range h.keys {
		if role == "main" {
			// ReplaceMain checks this digest under the thread lock, after exact receipt lookup.
			continue
		}
		if subtle.ConstantTimeCompare([]byte(change.Digest), []byte(hex.EncodeToString(key[:]))) == 1 {
			return nil, domain.Invalid
		}
	}

	return h.store.ReplaceMain(r.Context(), actor, h.bootstrapDigest(), change)
}
func (h handler) bootstrapDigest() string { key := h.keys["main"]; return hex.EncodeToString(key[:]) }
