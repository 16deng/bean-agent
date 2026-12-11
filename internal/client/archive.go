package client

import (
	"context"
	"fmt"
	"net/http"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) ArchivedCode(ctx context.Context, run int, attempt, hash string) ([]byte, error) {
	if run < 1 || !domain.ValidRequestKey(attempt) || !domain.ValidDigest(hash) {
		return nil, domain.Invalid
	}
	p := fmt.Sprintf("/v1/threads/ledger/deliveries/%d/attempts/%s/late/%s", run, attempt, hash)
	raw, err := c.call(ctx, "GET", p, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var v domain.ArchivedCode
	if !exactFields(raw, map[string]any{"run_id": &v.Run, "attempt_id": &v.Attempt, "sha256": &v.Hash, "source": &v.Code}) ||
		v.Run != run || v.Attempt != attempt || v.Hash != hash || domain.Hash(v.Code) != hash || !coding.Safe(v.Code) {
		return nil, domain.BadArtifact
	}
	return v.Code, nil
}
