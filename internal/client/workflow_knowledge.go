package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
)

// ReadWorkflowKnowledgeLayer sends one request. A successful disclosure spends
// budget even if the response is lost.
func (d DeviceClient) ReadWorkflowKnowledgeLayer(ctx context.Context, request domain.WorkflowKnowledgeRequest) (domain.WorkflowKnowledgeLayer, error) {
	if d.addr == "" || !domain.ValidDigest(d.ticket) {
		return domain.WorkflowKnowledgeLayer{}, domain.InvalidDeviceTicket
	}
	if err := request.Validate(); err != nil {
		return domain.WorkflowKnowledgeLayer{}, err
	}
	path := fmt.Sprintf("/v2/projects/%s/runs/%s/attempts/%d/knowledge-reads",
		url.PathEscape(request.ProjectID), url.PathEscape(request.RunID), request.Attempt)
	// The reply contains at most 8192 bytes encoded as base64, plus scope fields.
	var status int
	raw, err := (Client{Addr: d.addr}).requestWithReplyLimit(ctx, http.MethodPost, path, request, http.StatusOK, "Device "+d.ticket, true, &status, 16<<10)
	if err == ErrNoReply {
		return domain.WorkflowKnowledgeLayer{}, err
	}
	if err != nil {
		return domain.WorkflowKnowledgeLayer{}, workflowKnowledgeFault(raw, status)
	}
	var layer domain.WorkflowKnowledgeLayer
	var note, content json.RawMessage
	if !utf8.Valid(raw) || !exactFields(raw, map[string]any{
		"project_id": &layer.ProjectID, "plan_revision": &layer.PlanRevision, "plan_digest": &layer.PlanDigest,
		"issue_id": &layer.IssueID, "run_id": &layer.RunID, "attempt": &layer.Attempt, "note": &note, "level": &layer.Level,
		"layer_sha256": &layer.LayerHash, "bytes": &layer.Bytes, "content": &content,
	}) {
		return domain.WorkflowKnowledgeLayer{}, invalidReply
	}
	layer.Note, err = domain.DecodeWorkflowKnowledgeNote(note)
	if err != nil || layer.WorkflowKnowledgeRequest != request {
		return domain.WorkflowKnowledgeLayer{}, invalidReply
	}
	text, ok := knowledgeBytes(content)
	if !ok || len(text) != layer.Bytes || domain.Hash(text) != layer.LayerHash || (layer.Level == "full" && layer.LayerHash != request.Note.Digest) {
		return domain.WorkflowKnowledgeLayer{}, invalidReply
	}
	layer.Text = string(text)
	return layer, nil
}

func workflowKnowledgeFault(raw []byte, status int) error {
	var fault domain.Fault
	if !exactFields(raw, map[string]any{"error": &fault}) {
		return invalidReply
	}
	var want int
	switch fault {
	case domain.Invalid:
		want = http.StatusBadRequest
	case domain.InvalidDeviceTicket:
		want = http.StatusUnauthorized
	case domain.Denied:
		want = http.StatusForbidden
	case domain.Missing:
		want = http.StatusNotFound
	case domain.Stale, domain.WrongState, domain.BadArtifact, domain.KnowledgeBudget:
		want = http.StatusConflict
	case domain.Unavailable:
		want = http.StatusNotImplemented
	default:
		return invalidReply
	}
	if status != want {
		return invalidReply
	}
	return fault
}
