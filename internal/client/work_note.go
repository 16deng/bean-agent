package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

func workNoteFields(note *domain.WorkNoteRef) map[string]any {
	return map[string]any{"note_id": &note.ID, "issue_id": &note.Issue, "run_id": &note.Run, "attempt_id": &note.Attempt, "sha256": &note.Digest}
}

func (c Client) AppendWorkNote(ctx context.Context, run int, attempt, key string, in domain.WorkNoteInput) (domain.WorkNoteRef, error) {
	if run < 1 || !domain.ValidRequestKey(attempt) || !domain.ValidRequestKey(key) || in.Validate() != nil {
		return domain.WorkNoteRef{}, domain.Invalid
	}
	path := fmt.Sprintf("/v1/runs/%d/attempts/%s/work-notes/%s", run, attempt, key)
	raw, err := c.call(ctx, http.MethodPut, path, in, http.StatusOK)
	if err != nil {
		return domain.WorkNoteRef{}, err
	}
	var note domain.WorkNoteRef
	if !exactFields(raw, workNoteFields(&note)) || note.Validate() != nil || note.Run != run || note.Attempt != attempt || note.Digest != in.Digest {
		return domain.WorkNoteRef{}, invalidReply
	}
	return note, nil
}

func (c Client) ListWorkNotes(ctx context.Context, issue int, after int64) (domain.WorkNotePage, error) {
	if issue < 1 || after < 0 {
		return domain.WorkNotePage{}, domain.Invalid
	}
	path := fmt.Sprintf("/v1/threads/ledger/issues/%d/work-notes?after=%d", issue, after)
	raw, err := c.call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return domain.WorkNotePage{}, err
	}
	var page domain.WorkNotePage
	var items []json.RawMessage
	var next *int64
	var more *bool
	if !exactFields(raw, map[string]any{"issue_id": &page.Issue, "next_after": &next, "more_notes": &more, "notes": &items}) ||
		page.Issue != issue || next == nil || more == nil || items == nil || len(items) > domain.WorkNotePageSize || (*more && len(items) != domain.WorkNotePageSize) {
		return domain.WorkNotePage{}, invalidReply
	}
	page.NextAfter, page.More = *next, *more
	page.Notes = make([]domain.WorkNoteRef, 0, len(items))
	last := after
	for _, item := range items {
		var note domain.WorkNoteRef
		if !exactFields(item, workNoteFields(&note)) || note.Validate() != nil || note.Issue != issue || note.ID <= last {
			return domain.WorkNotePage{}, invalidReply
		}
		page.Notes = append(page.Notes, note)
		last = note.ID
	}
	if page.NextAfter != last {
		return domain.WorkNotePage{}, invalidReply
	}
	return page, nil
}

func (c Client) ReadWorkNote(ctx context.Context, issue int, id int64, digest string) (domain.WorkNote, error) {
	if issue < 1 || id < 1 || !domain.ValidDigest(digest) {
		return domain.WorkNote{}, domain.Invalid
	}
	path := fmt.Sprintf("/v1/threads/ledger/issues/%d/work-notes/%d/%s", issue, id, digest)
	raw, err := c.call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return domain.WorkNote{}, err
	}
	var note domain.WorkNote
	fields := workNoteFields(&note.WorkNoteRef)
	fields["markdown"] = &note.Markdown
	if !exactFields(raw, fields) || note.Validate() != nil || note.Issue != issue || note.ID != id || note.Digest != digest {
		return domain.WorkNote{}, invalidReply
	}
	return note, nil
}
