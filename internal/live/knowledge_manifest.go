package live

import (
	"context"
	"encoding/json"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func readManifestTool(ctx context.Context, c client.Client, work domain.Work, j *journal, raw json.RawMessage) (domain.KnowledgeLayer, error) {
	var req struct {
		Alias string `json:"alias"`
		Level string `json:"level"`
	}
	if decode(raw, &req) != nil || !domain.ValidProjectMarkdownAlias(req.Alias) || !domain.ValidKnowledgeLevel(req.Level) {
		return domain.KnowledgeLayer{}, domain.Invalid
	}
	entry, ok := work.KnowledgeManifest.Entry(req.Alias)
	if !ok {
		return domain.KnowledgeLayer{}, domain.Missing
	}
	result, err := c.ManifestLayer(ctx, work.Run, work.Attempt, entry.ProjectMarkdownReceipt, req.Level)
	if err != nil {
		return domain.KnowledgeLayer{}, err
	}
	if result.LayerHash != entry.LayerHash(req.Level) || result.Bytes > work.KnowledgeManifest.BudgetBytes {
		return domain.KnowledgeLayer{}, domain.BadArtifact
	}
	j.append(Event{Role: "worker", Action: "read_approved_knowledge", Alias: entry.Alias, Hash: result.Hash, Level: result.Level, LayerHash: result.LayerHash, Bytes: result.Bytes})
	return result, nil
}
