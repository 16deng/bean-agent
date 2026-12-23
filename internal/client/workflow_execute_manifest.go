package client

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/16deng/bean-agent/internal/domain"
)

// ReadWorkflowExecuteManifest returns only the approved selection for the
// exact running attempt. It does not download patches or charge knowledge.
func (d DeviceClient) ReadWorkflowExecuteManifest(ctx context.Context, projectID string, request domain.WorkflowStartRequest) (domain.WorkflowExecuteManifest, error) {
	raw, err := d.requestWorkflowExecution(ctx, http.MethodPost, projectID, request, "execute-input-manifest")
	if err != nil {
		return domain.WorkflowExecuteManifest{}, err
	}
	var manifest domain.WorkflowExecuteManifest
	var upstream []json.RawMessage
	var knowledge json.RawMessage
	var checks *domain.WorkflowChecks
	fields := workflowExecutionReceiptFields(&manifest.WorkflowStartReceipt)
	fields["issue_key"], fields["title"], fields["role"] = &manifest.IssueKey, &manifest.Title, &manifest.Role
	fields["write_paths"], fields["checks_resolved"], fields["upstream_deliveries"] = &manifest.WritePaths, &checks, &upstream
	if !domain.ValidWorkflowJSONText(raw) || !receiptFields(raw, fields, map[string]any{
		"knowledge_manifest": &knowledge, "parent_issue_key": &manifest.ParentIssueKey, "parent_title": &manifest.ParentTitle,
	}) ||
		!validWorkflowExecutionReceipt(manifest.WorkflowStartReceipt, projectID, request) || upstream == nil || checks == nil {
		return domain.WorkflowExecuteManifest{}, invalidReply
	}
	manifest.ChecksResolved = *checks
	manifest.UpstreamDeliveries, err = decodeWorkflowUpstreamDeliveries(upstream)
	if err != nil {
		return domain.WorkflowExecuteManifest{}, err
	}
	if len(knowledge) != 0 {
		manifest.KnowledgeManifest, err = decodeWorkflowManifestKnowledge(knowledge)
		if err != nil {
			return domain.WorkflowExecuteManifest{}, err
		}
	}
	if manifest.ValidateScope() != nil {
		return domain.WorkflowExecuteManifest{}, invalidReply
	}
	seen := make(map[string]bool, len(manifest.UpstreamDeliveries))
	for _, pin := range manifest.UpstreamDeliveries {
		if pin.IssueKey == manifest.IssueKey || seen[pin.DeliveryID] {
			return domain.WorkflowExecuteManifest{}, invalidReply
		}
		seen[pin.DeliveryID] = true
	}
	return manifest, nil
}

func decodeWorkflowManifestKnowledge(raw []byte) (*domain.KnowledgeManifest, error) {
	var manifest domain.KnowledgeManifest
	var entries []json.RawMessage
	if !exactFields(raw, map[string]any{"budget_bytes": &manifest.BudgetBytes, "entries": &entries}) || entries == nil {
		return nil, invalidReply
	}
	manifest.Entries = make([]domain.KnowledgeEntry, len(entries))
	for i, rawEntry := range entries {
		entry := &manifest.Entries[i]
		var summary json.RawMessage
		if !receiptFields(rawEntry, map[string]any{
			"alias": &entry.Alias, "version": &entry.Version, "sha256": &entry.Digest,
			"reason": &entry.Reason, "title_sha256": &entry.TitleHash,
		}, map[string]any{"summary_sha256": &summary}) {
			return nil, invalidReply
		}
		if summary != nil && (json.Unmarshal(summary, &entry.SummaryHash) != nil || !domain.ValidDigest(entry.SummaryHash)) {
			return nil, invalidReply
		}
	}
	return &manifest, nil
}
