package client

import (
	"context"
	"fmt"
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) CurateProjectMarkdown(ctx context.Context, alias string, req domain.ProjectMarkdownCuration) (domain.CuratedProjectMarkdown, error) {
	var receipt domain.CuratedProjectMarkdown
	if err := req.Validate(alias); err != nil {
		return receipt, err
	}
	path := "/v1/threads/ledger/project-markdown/" + alias + "/curate"
	if err := c.Value(ctx, http.MethodPost, path, req, &receipt); err != nil {
		return domain.CuratedProjectMarkdown{}, err
	}
	selected := domain.ProjectMarkdownReceipt{Alias: alias, Version: *req.Expected + 1, Digest: req.Digest}
	if receipt.Validate() != nil || receipt.ProjectMarkdownReceipt != selected || !req.Source.Matches(receipt.Source) {
		return domain.CuratedProjectMarkdown{}, invalidReply
	}
	return receipt, nil
}

func (c Client) CurateProjectMarkdownMany(ctx context.Context, alias string, req domain.ProjectMarkdownMultiCuration) (domain.ProjectMarkdownLineage, error) {
	var receipt domain.ProjectMarkdownLineage
	if err := req.Validate(alias); err != nil {
		return receipt, err
	}
	path := "/v1/threads/ledger/project-markdown/" + alias + "/curate-many"
	if err := c.Value(ctx, http.MethodPost, path, req, &receipt); err != nil {
		return domain.ProjectMarkdownLineage{}, err
	}
	selected := domain.ProjectMarkdownReceipt{Alias: alias, Version: *req.Expected + 1, Digest: req.Digest}
	if receipt.Validate() != nil || receipt.ProjectMarkdownReceipt != selected || len(receipt.Sources) != len(req.Sources) {
		return domain.ProjectMarkdownLineage{}, invalidReply
	}
	for i, source := range req.Sources {
		if !source.Matches(receipt.Sources[i]) {
			return domain.ProjectMarkdownLineage{}, invalidReply
		}
	}
	return receipt, nil
}

func (c Client) ProjectMarkdownProvenance(ctx context.Context, selected domain.ProjectMarkdownReceipt) (domain.CuratedProjectMarkdown, error) {
	var receipt domain.CuratedProjectMarkdown
	if err := selected.Validate(); err != nil {
		return receipt, err
	}
	path := fmt.Sprintf("/v1/threads/ledger/project-markdown/%s/%d/%s/source", selected.Alias, selected.Version, selected.Digest)
	if err := c.Value(ctx, http.MethodGet, path, nil, &receipt); err != nil {
		return domain.CuratedProjectMarkdown{}, err
	}
	if receipt.Validate() != nil || receipt.ProjectMarkdownReceipt != selected {
		return domain.CuratedProjectMarkdown{}, invalidReply
	}
	return receipt, nil
}

func (c Client) ProjectMarkdownSources(ctx context.Context, selected domain.ProjectMarkdownReceipt) (domain.ProjectMarkdownLineage, error) {
	var receipt domain.ProjectMarkdownLineage
	if err := selected.Validate(); err != nil {
		return receipt, err
	}
	path := fmt.Sprintf("/v1/threads/ledger/project-markdown/%s/%d/%s/sources", selected.Alias, selected.Version, selected.Digest)
	if err := c.Value(ctx, http.MethodGet, path, nil, &receipt); err != nil {
		return domain.ProjectMarkdownLineage{}, err
	}
	if receipt.Validate() != nil || receipt.ProjectMarkdownReceipt != selected {
		return domain.ProjectMarkdownLineage{}, invalidReply
	}
	return receipt, nil
}
