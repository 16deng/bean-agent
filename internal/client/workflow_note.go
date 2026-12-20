package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
)

func (c Client) PublishWorkflowNote(ctx context.Context, projectID, alias string, save domain.ProjectMarkdownSave) (domain.ProjectMarkdownReceipt, error) {
	if !domain.ValidProjectID(projectID) || save.Validate(alias) != nil || bytes.IndexByte(save.Content, 0) >= 0 {
		return domain.ProjectMarkdownReceipt{}, domain.Invalid
	}
	want := domain.ProjectMarkdownReceipt{Alias: alias, Version: *save.Expected + 1, Digest: save.Digest}
	path := workflowNotesPath(projectID) + "/" + url.PathEscape(alias)
	raw, err := c.call(ctx, http.MethodPut, path, save, http.StatusOK)
	if err != nil {
		return domain.ProjectMarkdownReceipt{}, err
	}
	var receipt domain.ProjectMarkdownReceipt
	if !exactFields(raw, workflowNoteFields(&receipt)) || receipt != want {
		return domain.ProjectMarkdownReceipt{}, invalidReply
	}
	return receipt, nil
}

func (c Client) SearchWorkflowNotes(ctx context.Context, projectID string, q domain.ProjectMarkdownSearch) (domain.ProjectMarkdownIndex, error) {
	if !domain.ValidProjectID(projectID) || q.Validate() != nil {
		return domain.ProjectMarkdownIndex{}, domain.Invalid
	}
	query := url.Values{"query": {q.Query}, "after": {q.After}}
	raw, err := c.call(ctx, http.MethodGet, workflowNotesPath(projectID)+"?"+query.Encode(), nil, http.StatusOK)
	if err != nil {
		return domain.ProjectMarkdownIndex{}, err
	}
	var items []json.RawMessage
	var cursor json.RawMessage
	if !receiptFields(raw, map[string]any{"entries": &items}, map[string]any{"next_after": &cursor}) ||
		items == nil || len(items) > domain.ProjectMarkdownPageSize {
		return domain.ProjectMarkdownIndex{}, invalidReply
	}
	page := domain.ProjectMarkdownIndex{Entries: make([]domain.ProjectMarkdownReceipt, len(items))}
	last := q.After
	for i, item := range items {
		entry := &page.Entries[i]
		if !exactFields(item, workflowNoteFields(entry)) || entry.Validate() != nil || entry.Alias <= last {
			return domain.ProjectMarkdownIndex{}, invalidReply
		}
		last = entry.Alias
	}
	if len(cursor) != 0 && (cursor[0] != '"' || json.Unmarshal(cursor, &page.NextAfter) != nil) {
		return domain.ProjectMarkdownIndex{}, invalidReply
	}
	if page.NextAfter != "" && (len(items) != domain.ProjectMarkdownPageSize || page.NextAfter != last) {
		return domain.ProjectMarkdownIndex{}, invalidReply
	}
	return page, nil
}

func (c Client) WorkflowNote(ctx context.Context, projectID, alias string, version int) (domain.ProjectMarkdown, error) {
	if !domain.ValidProjectID(projectID) || !domain.ValidProjectMarkdownAlias(alias) || version < 1 || version > domain.MaxProjectMarkdownVersion {
		return domain.ProjectMarkdown{}, domain.Invalid
	}
	path := workflowNotesPath(projectID) + "/" + url.PathEscape(alias) + "/versions/" + strconv.Itoa(version)
	raw, err := c.call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return domain.ProjectMarkdown{}, err
	}
	var note domain.ProjectMarkdown
	var content string
	fields := workflowNoteFields(&note.ProjectMarkdownReceipt)
	fields["content"] = &content
	if !exactFields(raw, fields) || note.Alias != alias || note.Version != version {
		return domain.ProjectMarkdown{}, invalidReply
	}
	note.Content, err = base64.StdEncoding.DecodeString(content)
	if err != nil || base64.StdEncoding.EncodeToString(note.Content) != content || note.Validate() != nil || bytes.IndexByte(note.Content, 0) >= 0 {
		return domain.ProjectMarkdown{}, invalidReply
	}
	return note, nil
}

func workflowNotesPath(projectID string) string {
	return "/v2/projects/" + url.PathEscape(projectID) + "/notes"
}

func workflowNoteFields(note *domain.ProjectMarkdownReceipt) map[string]any {
	return map[string]any{"alias": &note.Alias, "version": &note.Version, "sha256": &note.Digest}
}

func (c Client) ImportWorkflowQBaseNote(ctx context.Context, projectID, alias string, req domain.WorkflowQBaseNoteImport) (domain.WorkflowNoteQBaseOrigin, error) {
	if !domain.ValidProjectID(projectID) || req.Validate(alias) != nil {
		return domain.WorkflowNoteQBaseOrigin{}, domain.Invalid
	}
	path := workflowNotesPath(projectID) + "/" + url.PathEscape(alias) + "/qbase-import"
	raw, err := c.call(ctx, http.MethodPut, path, req, http.StatusOK)
	if err != nil {
		return domain.WorkflowNoteQBaseOrigin{}, err
	}
	origin, ok := parseWorkflowNoteQBaseOrigin(raw)
	if !ok || origin.Alias != alias || origin.Version != *req.Expected+1 || origin.Digest != req.Digest || !equalQBaseSource(origin.Source, req.Source) {
		return domain.WorkflowNoteQBaseOrigin{}, invalidReply
	}
	return origin, nil
}

func (c Client) WorkflowNoteQBaseSource(ctx context.Context, projectID, alias string, version int) (domain.WorkflowNoteQBaseOrigin, error) {
	if !domain.ValidProjectID(projectID) || !domain.ValidProjectMarkdownAlias(alias) || version < 1 || version > domain.MaxProjectMarkdownVersion {
		return domain.WorkflowNoteQBaseOrigin{}, domain.Invalid
	}
	path := workflowNotesPath(projectID) + "/" + url.PathEscape(alias) + "/versions/" + strconv.Itoa(version) + "/qbase-source"
	raw, err := c.call(ctx, http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		return domain.WorkflowNoteQBaseOrigin{}, err
	}
	origin, ok := parseWorkflowNoteQBaseOrigin(raw)
	if !ok || origin.Alias != alias || origin.Version != version {
		return domain.WorkflowNoteQBaseOrigin{}, invalidReply
	}
	return origin, nil
}

func parseWorkflowNoteQBaseOrigin(raw []byte) (domain.WorkflowNoteQBaseOrigin, bool) {
	var origin domain.WorkflowNoteQBaseOrigin
	var rawSource json.RawMessage
	fields := workflowNoteFields(&origin.ProjectMarkdownReceipt)
	fields["source"] = &rawSource
	if !exactFields(raw, fields) || len(rawSource) == 0 {
		return domain.WorkflowNoteQBaseOrigin{}, false
	}
	var vaultName, rangeRaw json.RawMessage
	if !receiptFields(rawSource,
		map[string]any{"kind": &origin.Source.Kind, "rel_path": &origin.Source.RelPath, "source_sha256": &origin.Source.SourceSHA256},
		map[string]any{"vault_name": &vaultName, "range_bytes": &rangeRaw},
	) {
		return domain.WorkflowNoteQBaseOrigin{}, false
	}
	if len(vaultName) != 0 {
		if vaultName[0] != '"' || json.Unmarshal(vaultName, &origin.Source.VaultName) != nil || origin.Source.VaultName == "" {
			return domain.WorkflowNoteQBaseOrigin{}, false
		}
	}
	if len(rangeRaw) != 0 {
		var r domain.QBaseByteRange
		if rangeRaw[0] != '[' || json.Unmarshal(rangeRaw, &r) != nil {
			return domain.WorkflowNoteQBaseOrigin{}, false
		}
		origin.Source.RangeBytes = &r
	}
	if origin.Validate() != nil {
		return domain.WorkflowNoteQBaseOrigin{}, false
	}
	return origin, true
}

func equalQBaseSource(a, b domain.QBaseFileSource) bool {
	if a.Kind != b.Kind || a.VaultName != b.VaultName || a.RelPath != b.RelPath || a.SourceSHA256 != b.SourceSHA256 {
		return false
	}
	if (a.RangeBytes == nil) != (b.RangeBytes == nil) {
		return false
	}
	if a.RangeBytes != nil && *a.RangeBytes != *b.RangeBytes {
		return false
	}
	return true
}
