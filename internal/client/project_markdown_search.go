package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) SearchProjectMarkdown(ctx context.Context, req domain.ProjectMarkdownSearch) (domain.ProjectMarkdownIndex, error) {
	var page domain.ProjectMarkdownIndex
	if err := req.Validate(); err != nil {
		return page, err
	}
	query := url.Values{"query": {req.Query}, "after": {req.After}}
	if err := c.Value(ctx, http.MethodGet, "/v1/threads/ledger/project-markdown?"+query.Encode(), nil, &page); err != nil {
		return domain.ProjectMarkdownIndex{}, err
	}
	if page.Entries == nil || len(page.Entries) > domain.ProjectMarkdownPageSize {
		return domain.ProjectMarkdownIndex{}, invalidReply
	}
	last := req.After
	for _, entry := range page.Entries {
		if entry.Validate() != nil || entry.Alias <= last {
			return domain.ProjectMarkdownIndex{}, invalidReply
		}
		last = entry.Alias
	}
	if page.NextAfter != "" && (len(page.Entries) != domain.ProjectMarkdownPageSize || page.NextAfter != last) {
		return domain.ProjectMarkdownIndex{}, invalidReply
	}
	return page, nil
}
