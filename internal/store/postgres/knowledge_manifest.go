package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
)

func bindManifest(spec *domain.Spec, manifest *domain.KnowledgeManifest, planDigest string) error {
	if manifest == nil {
		return nil
	}
	spec.ManifestHash = manifest.Digest()
	if !manifest.Matches(spec.ManifestHash) || spec.Validate() != nil || spec.Digest() != planDigest {
		return domain.BadArtifact
	}
	return nil
}

func (s *Store) DraftKnowledgePair(ctx context.Context, actor string, host *project.Host, in domain.KnowledgePairDraft) (domain.Plan, error) {
	root, err := markdownRoot(actor, host)
	if err != nil {
		return domain.Plan{}, err
	}
	if err := in.Validate(); err != nil {
		return domain.Plan{}, err
	}
	spec := domain.CodingSpec(in.Acceptor)
	spec.Reviewer = in.Reviewer
	manifest := domain.KnowledgeManifest{BudgetBytes: in.BudgetBytes}
	var plan domain.Plan
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx); err != nil {
			return err
		}
		for _, choice := range in.Choices {
			doc, err := readProjectMarkdown(ctx, tx, root, choice.ProjectMarkdownReceipt)
			if err != nil {
				return err
			}
			draft := domain.DraftInput{Spec: spec, KnowledgeBytes: doc.Content}
			draft.KnowledgeHash = choice.Digest
			if err := draft.Validate(); err != nil {
				return err
			}
			note := domain.KnowledgeRead{Hash: choice.Digest, Text: string(doc.Content)}
			title, err := note.Layer("title", domain.MaxKnowledgeBytes)
			if err != nil {
				return err
			}
			summary, err := note.Layer("summary", domain.MaxKnowledgeBytes)
			if err != nil && err != domain.Missing {
				return err
			}
			manifest.Entries = append(manifest.Entries, domain.KnowledgeEntry{KnowledgeChoice: choice, TitleHash: title.LayerHash, SummaryHash: summary.LayerHash})
		}
		spec.ManifestHash = manifest.Digest()
		var err error
		plan, err = insertDraft(ctx, tx, actor, domain.DraftInput{Spec: spec}, nil, &manifest)
		return err
	})
	if err != nil {
		return domain.Plan{}, err
	}
	return plan, nil
}

func (s *Store) ReadManifestLayer(ctx context.Context, host *project.Host, run int, attempt string, source domain.ProjectMarkdownReceipt, level string) (domain.KnowledgeLayer, error) {
	if run < 1 || !domain.ValidRequestKey(attempt) || source.Validate() != nil || !domain.ValidKnowledgeLevel(level) {
		return domain.KnowledgeLayer{}, domain.Invalid
	}
	if host == nil || host.Identity() == "" {
		return domain.KnowledgeLayer{}, domain.Unavailable
	}
	var layer domain.KnowledgeLayer
	// Use the discussion lock shared by approvals and attempt transitions.
	// Reading and debiting a layer happen together, even across workers.
	_, err := s.change(ctx, run, func(tx pgx.Tx, v record) error {
		m := v.KnowledgeManifest
		if m == nil || !v.active || v.RunState != "running" || v.Attempt != attempt {
			return domain.Missing
		}
		if v.boundRoot != host.Identity() {
			return domain.Denied
		}
		entry, ok := m.Entry(source.Alias)
		if !ok || entry.ProjectMarkdownReceipt != source {
			return domain.Missing
		}
		remaining := m.BudgetBytes - v.knowledgeBytesUsed
		if remaining < 0 {
			return domain.BadArtifact
		}
		if remaining == 0 {
			return domain.KnowledgeBudget
		}
		doc, err := readProjectMarkdown(ctx, tx, v.boundRoot, source)
		if err != nil {
			return err
		}
		note := domain.KnowledgeRead{Run: run, Attempt: attempt, Hash: source.Digest, Text: string(doc.Content)}
		layer, err = note.Layer(level, remaining)
		if err != nil {
			return err
		}
		if layer.LayerHash != entry.LayerHash(level) {
			return domain.BadArtifact
		}
		_, err = tx.Exec(ctx, "UPDATE bean_runs SET knowledge_bytes_used=knowledge_bytes_used+$2 WHERE id=$1", run, layer.Bytes)
		return err
	})
	if err != nil {
		return domain.KnowledgeLayer{}, err
	}
	return layer, nil
}
