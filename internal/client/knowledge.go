package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) Knowledge(ctx context.Context, run int, attempt, hash string) (v domain.KnowledgeRead, err error) {
	if run < 1 || !domain.ValidRequestKey(attempt) || !domain.ValidDigest(hash) {
		return v, domain.Invalid
	}
	path := fmt.Sprintf("/v1/runs/%d/attempts/%s/knowledge/%s", run, attempt, hash)
	raw, err := c.knowledgeCall(ctx, http.MethodGet, path)
	if err != nil {
		return v, err
	}
	var content json.RawMessage
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{"run_id": &v.Run, "attempt_id": &v.Attempt, "knowledge_sha256": &v.Hash, "content": &content}) ||
		v.Run != run || v.Attempt != attempt || v.Hash != hash {
		return domain.KnowledgeRead{}, domain.BadArtifact
	}
	b, ok := knowledgeBytes(content)
	if !ok || domain.Hash(b) != hash {
		return domain.KnowledgeRead{}, domain.BadArtifact
	}
	v.Text = string(b)
	return v, nil
}

// A model also sees tool errors. Only pass fixed protocol codes across that boundary.
func (c Client) knowledgeCall(ctx context.Context, method, path string) (json.RawMessage, error) {
	raw, err := c.call(ctx, method, path, nil, http.StatusOK)
	switch err {
	case nil:
		return raw, nil
	case domain.Invalid, domain.Denied, domain.Missing, domain.BadArtifact, domain.KnowledgeBudget, domain.Unavailable, domain.Fault("unauthenticated"), domain.Fault("internal_error"), ErrNoReply:
		return nil, err
	default:
		return nil, domain.BadArtifact
	}
}

func knowledgeBytes(raw json.RawMessage) ([]byte, bool) {
	var s string
	if len(raw) < 2 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return nil, false
	}
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	return b, err == nil && len(b) > 0 && len(b) <= domain.MaxKnowledgeBytes && utf8.Valid(b) && base64.StdEncoding.EncodeToString(b) == s
}

func (c Client) KnowledgeLayer(ctx context.Context, run int, attempt, hash, level string, limit int) (v domain.KnowledgeLayer, err error) {
	if run < 1 || !domain.ValidRequestKey(attempt) || !domain.ValidDigest(hash) || !domain.ValidKnowledgeLevel(level) || limit < 0 || limit > domain.MaxKnowledgeBytes {
		return v, domain.Invalid
	}
	path := fmt.Sprintf("/v1/runs/%d/attempts/%s/knowledge/%s/layers/%s?max_bytes=%d", run, attempt, hash, level, limit)
	raw, err := c.knowledgeCall(ctx, http.MethodGet, path)
	if err != nil {
		return v, err
	}
	return decodeKnowledgeLayer(raw, run, attempt, hash, level, limit)
}

func (c Client) ManifestLayer(ctx context.Context, run int, attempt string, source domain.ProjectMarkdownReceipt, level string) (domain.KnowledgeLayer, error) {
	if run < 1 || !domain.ValidRequestKey(attempt) || source.Validate() != nil || !domain.ValidKnowledgeLevel(level) {
		return domain.KnowledgeLayer{}, domain.Invalid
	}
	path := fmt.Sprintf("/v1/runs/%d/attempts/%s/knowledge-manifest/%s/%d/%s/layers/%s", run, attempt, source.Alias, source.Version, source.Digest, level)
	raw, err := c.knowledgeCall(ctx, http.MethodPost, path)
	if err != nil {
		return domain.KnowledgeLayer{}, err
	}
	return decodeKnowledgeLayer(raw, run, attempt, source.Digest, level, domain.MaxKnowledgeBytes)
}

func decodeKnowledgeLayer(raw []byte, run int, attempt, hash, level string, limit int) (v domain.KnowledgeLayer, err error) {
	var content json.RawMessage
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{"run_id": &v.Run, "attempt_id": &v.Attempt, "knowledge_sha256": &v.Hash, "content": &content,
		"level": &v.Level, "layer_sha256": &v.LayerHash, "bytes": &v.Bytes}) ||
		v.Run != run || v.Attempt != attempt || v.Hash != hash || v.Level != level || v.Bytes < 1 || v.Bytes > limit {
		return domain.KnowledgeLayer{}, domain.BadArtifact
	}
	b, ok := knowledgeBytes(content)
	if !ok || len(b) != v.Bytes || domain.Hash(b) != v.LayerHash || (level == "full" && v.LayerHash != hash) {
		return domain.KnowledgeLayer{}, domain.BadArtifact
	}
	v.Text = string(b)
	return v, nil
}
