package client

import (
	"context"
	"fmt"
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) ExportProjectMarkdown(ctx context.Context, selected domain.ProjectMarkdownReceipt, span *domain.ProjectMarkdownSpan) (domain.ProjectMarkdownExport, error) {
	var result domain.ProjectMarkdownExport
	if err := selected.Validate(); err != nil {
		return result, err
	}
	path := fmt.Sprintf("/v1/threads/ledger/project-markdown/%s/%d/%s/export", selected.Alias, selected.Version, selected.Digest)
	if span != nil {
		if err := span.Validate(); err != nil {
			return result, err
		}
		path += fmt.Sprintf("?start=%d&end=%d", span.Start, span.End)
	}
	if err := c.Value(ctx, http.MethodGet, path, nil, &result); err != nil {
		return domain.ProjectMarkdownExport{}, err
	}
	if !result.Matches(selected, span) {
		return domain.ProjectMarkdownExport{}, invalidReply
	}
	return result, nil
}

func (c Client) ImportProjectMarkdown(ctx context.Context, alias string, req domain.ProjectMarkdownImport) (domain.ImportedProjectMarkdown, error) {
	var result domain.ImportedProjectMarkdown
	save, err := req.Save(alias)
	if err != nil {
		return result, err
	}
	path := "/v1/threads/ledger/project-markdown/" + alias + "/import"
	if err := c.Value(ctx, http.MethodPost, path, req, &result); err != nil {
		return domain.ImportedProjectMarkdown{}, err
	}
	selected := domain.ProjectMarkdownReceipt{Alias: alias, Version: *save.Expected + 1, Digest: save.Digest}
	if result.Validate() != nil || result.ProjectMarkdownReceipt != selected || result.Origin != req.Export.Origin || result.ExportDigest != req.Export.Digest {
		return domain.ImportedProjectMarkdown{}, invalidReply
	}
	return result, nil
}

func (c Client) ProjectMarkdownImportOrigin(ctx context.Context, selected domain.ProjectMarkdownReceipt) (domain.ImportedProjectMarkdown, error) {
	var result domain.ImportedProjectMarkdown
	if err := selected.Validate(); err != nil {
		return result, err
	}
	path := fmt.Sprintf("/v1/threads/ledger/project-markdown/%s/%d/%s/origin", selected.Alias, selected.Version, selected.Digest)
	if err := c.Value(ctx, http.MethodGet, path, nil, &result); err != nil {
		return domain.ImportedProjectMarkdown{}, err
	}
	if result.Validate() != nil || result.ProjectMarkdownReceipt != selected {
		return domain.ImportedProjectMarkdown{}, invalidReply
	}
	return result, nil
}
