package control

import (
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func (h handler) reviewInput(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	run, err := runNumber(r)
	if err != nil {
		return nil, err
	}
	attempt := r.PathValue("attempt")
	digest := r.PathValue("sha")
	if !domain.ValidRequestKey(attempt) || !domain.ValidDigest(digest) {
		return nil, domain.Invalid
	}
	return h.store.ReviewInput(r.Context(), actor, run, attempt, digest)
}

func (h handler) review(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "owner" {
		return nil, domain.Denied
	}
	run, err := runNumber(r)
	if err != nil {
		return nil, err
	}
	var in struct {
		Attempt  string `json:"attempt_id"`
		Digest   string `json:"candidate_sha256"`
		Verdict  string `json:"verdict"`
		Reason   string `json:"reason"`
		Evidence string `json:"evidence"`
	}
	if err = input(w, r, &in); err != nil {
		return nil, err
	}
	if !domain.ValidRequestKey(in.Attempt) || !domain.ValidDigest(in.Digest) {
		return nil, domain.Invalid
	}
	return h.store.Review(r.Context(), actor, run, domain.Review{
		Run:      run,
		Attempt:  in.Attempt,
		Digest:   in.Digest,
		Verdict:  in.Verdict,
		Reason:   in.Reason,
		Evidence: in.Evidence,
	})
}

func (h handler) reviewStatus(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	run, err := runNumber(r)
	if err != nil {
		return nil, err
	}
	return h.store.ReviewStatus(r.Context(), run)
}

func (h handler) rework(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	if actor != "main" {
		return nil, domain.Denied
	}
	run, err := runNumber(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		Attempt string `json:"attempt_id"`
		Digest  string `json:"candidate_sha256"`
	}
	if err = input(w, r, &body); err != nil {
		return nil, err
	}
	return h.store.Rework(r.Context(), actor, run, body.Attempt, body.Digest, h.host)
}

func (h handler) reviewVersions(_ http.ResponseWriter, r *http.Request, _ string) (any, error) {
	run, err := runNumber(r)
	if err != nil {
		return nil, err
	}
	return h.store.ReviewVersions(r.Context(), run)
}
