package main

import (
	"context"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/store/postgres"
)

func openPinnedNote(ctx context.Context, c client.Client, args []string, out io.Writer) error {
	if len(args) != 2 || !domain.ValidDigest(args[1]) {
		return domain.Invalid
	}
	rev, err := postgres.Revision(args[0])
	if err != nil {
		return err
	}

	var p domain.Plan
	path := fmt.Sprintf("/v1/plans/ledger/revisions/%d", rev)
	if err := c.Value(ctx, "GET", path, nil, &p); err != nil {
		return err
	}
	if p.Revision != rev {
		return domain.Stale
	}
	// Historical approval is enough for reading; Active gates execution.
	if p.ApprovedBy == nil || *p.ApprovedBy != "owner" || p.ApprovedAt == nil {
		return domain.Unapproved
	}
	if p.Spec.KnowledgeHash == "" || p.KnowledgeText == "" {
		return domain.Missing
	}
	if p.Spec.KnowledgeHash != args[1] || !utf8.ValidString(p.KnowledgeText) || domain.Hash([]byte(p.KnowledgeText)) != args[1] {
		return domain.Stale
	}
	n, err := io.WriteString(out, p.KnowledgeText)
	if err == nil && n != len(p.KnowledgeText) {
		return io.ErrShortWrite
	}
	return err
}
