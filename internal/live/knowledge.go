package live

import (
	"context"
	"os"
	"strconv"
	"sync"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

// Only verified fingerprints and the remaining byte count reach the worker.
type knowledgeContext struct {
	mu        sync.Mutex
	hash      string
	expected  map[string]string
	remaining int
}

func sameKnowledgeSource(a, b *domain.ProjectMarkdownReceipt) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (o *Options) prepareApprovedKnowledge(plan domain.Plan) error {
	if ref := plan.KnowledgeSource; ref != nil && (ref.Validate() != nil || ref.Digest != plan.Spec.KnowledgeHash) {
		return domain.BadArtifact
	}
	knowledge, err := prepareKnowledge(plan.KnowledgeText, plan.Spec.KnowledgeHash, os.Getenv("BEAN_KNOWLEDGE_BUDGET_BYTES"))
	if err != nil {
		return err
	}
	o.knowledge, o.knowledgeSource = knowledge, plan.KnowledgeSource
	return nil
}

func prepareKnowledge(text, hash, setting string) (*knowledgeContext, error) {
	if hash == "" && text == "" {
		return nil, nil
	}
	if len(text) == 0 || len(text) > domain.MaxKnowledgeBytes || !utf8.ValidString(text) || domain.Hash([]byte(text)) != hash {
		return nil, domain.BadArtifact
	}
	budget := domain.MaxKnowledgeBytes
	if setting != "" {
		n, err := strconv.ParseUint(setting, 10, 16)
		if err != nil || n > domain.MaxKnowledgeBytes {
			return nil, domain.Invalid
		}
		budget = int(n)
	}
	k := &knowledgeContext{hash: hash, remaining: budget, expected: make(map[string]string)}
	src := domain.KnowledgeRead{Text: text, Hash: hash}
	for _, level := range []string{"title", "summary", "full"} {
		if v, err := src.Layer(level, domain.MaxKnowledgeBytes); err == nil {
			k.expected[level] = v.LayerHash
		}
	}
	return k, nil
}

func (k *knowledgeContext) read(ctx context.Context, c client.Client, run int, attempt, level string) (domain.KnowledgeLayer, error) {
	if k == nil {
		return domain.KnowledgeLayer{}, domain.Denied
	}
	if !domain.ValidKnowledgeLevel(level) {
		return domain.KnowledgeLayer{}, domain.Invalid
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.remaining == 0 {
		return domain.KnowledgeLayer{}, domain.KnowledgeBudget
	}
	v, err := c.KnowledgeLayer(ctx, run, attempt, k.hash, level, k.remaining)
	if err != nil {
		return domain.KnowledgeLayer{}, err
	}
	if v.LayerHash != k.expected[level] {
		return domain.KnowledgeLayer{}, domain.BadArtifact
	}
	k.remaining -= v.Bytes
	return v, nil
}
