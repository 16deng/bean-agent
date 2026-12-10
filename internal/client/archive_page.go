package client

import (
	"context"
	"fmt"
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) ArchivedVersions(ctx context.Context, run int, attempt, after string) (domain.ArchivePage, error) {
	if run < 1 || !domain.ValidRequestKey(attempt) || (after != "" && !domain.ValidDigest(after)) {
		return domain.ArchivePage{}, domain.Invalid
	}
	p := fmt.Sprintf("/v1/threads/ledger/deliveries/%d/attempts/%s/late", run, attempt)
	if after != "" {
		p += "?after=" + after
	}
	raw, err := c.call(ctx, http.MethodGet, p, nil, http.StatusOK)
	if err != nil {
		return domain.ArchivePage{}, err
	}
	var page domain.ArchivePage
	var next *string // A JSON null must not be mistaken for an empty string.
	if !exactFields(raw, map[string]any{
		"run_id": &page.Run, "attempt_id": &page.Attempt,
		"sha256s": &page.Hashes, "next_after": &next,
	}) || page.Run != run || page.Attempt != attempt || page.Hashes == nil ||
		len(page.Hashes) > domain.ArchivePageSize || next == nil {
		return domain.ArchivePage{}, invalidReply
	}
	last := after
	for _, hash := range page.Hashes {
		if !domain.ValidDigest(hash) || hash <= last {
			return domain.ArchivePage{}, invalidReply
		}
		last = hash
	}
	if *next != "" && (len(page.Hashes) != domain.ArchivePageSize || *next != last) {
		return domain.ArchivePage{}, invalidReply
	}
	page.Next = *next
	return page, nil
}
