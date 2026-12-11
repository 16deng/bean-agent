package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func (h handler) selectFollow(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	revision, err := postgres.Revision(r.PathValue("rev"))
	if err != nil {
		return nil, err
	}
	var in domain.FollowSelectionInput
	if err := input(w, r, &in); err != nil {
		return nil, err
	}
	return h.store.SelectFollow(r.Context(), actor, revision, in)
}

func (h handler) claimFollow(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "main" {
		return nil, domain.Denied
	}
	var in domain.FollowClaimInput
	if err := input(w, r, &in); err != nil {
		return nil, err
	}
	receipt, replayed, err := h.store.ClaimFollow(r.Context(), actor, in, h.observer)
	if err != nil {
		return nil, err
	}
	return domain.FollowResult{FollowReceipt: receipt, Replayed: replayed}, nil
}

func (h handler) followPresence(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	return h.store.FollowPresence(r.Context(), h.bootstrapDigest(), h.observer)
}
