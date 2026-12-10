package client

import (
	"context"
	"fmt"
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) Knowledge(ctx context.Context, run int, attempt, hash string) (v domain.KnowledgeRead, err error) {
	if run < 1 || !domain.ValidRequestKey(attempt) || !domain.ValidDigest(hash) {
		return v, domain.Invalid
	}
	path := fmt.Sprintf("/v1/runs/%d/attempts/%s/knowledge/%s", run, attempt, hash)
	raw, err := c.call(ctx, "GET", path, nil, http.StatusOK)
	if err != nil {
		return v, err
	}
	if !exactFields(raw, map[string]any{"run_id": &v.Run, "attempt_id": &v.Attempt, "knowledge_sha256": &v.Hash, "text": &v.Text}) ||
		v.Run != run || v.Attempt != attempt || v.Hash != hash || len(v.Text) == 0 || len(v.Text) > domain.MaxKnowledgeBytes || domain.Hash([]byte(v.Text)) != hash {
		return domain.KnowledgeRead{}, domain.BadArtifact
	}
	return v, nil
}
