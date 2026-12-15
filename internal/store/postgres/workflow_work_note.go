package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// AcceptedWorkflowWorkNote returns the exact worker note attached to an
// owner-accepted delivery. Reading it confers no permission to publish it.
func (s *Store) AcceptedWorkflowWorkNote(ctx context.Context, actor, projectID, deliveryID, digest string) (domain.WorkflowWorkNote, error) {
	if actor != "owner" && actor != "main" {
		return domain.WorkflowWorkNote{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || !domain.ValidRequestKey(deliveryID) || !domain.ValidDigest(digest) {
		return domain.WorkflowWorkNote{}, domain.Invalid
	}
	var out domain.WorkflowWorkNote
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := checkMainFence(ctx, tx); err != nil {
			return err
		}
		var c domain.WorkflowExecuteCompletion
		var savedPatch, savedPayload string
		var checks []byte
		var noteID, body *string
		err := tx.QueryRow(ctx, `SELECT i.project_id, i.plan_revision, p.digest, d.issue_id, d.run_id,
			d.attempt, d.completion_key, d.patch_text, d.patch_sha256, d.checks_json, d.summary,
			d.payload_sha256, n.note_id, n.body
			FROM bean_v2_deliveries d
			JOIN bean_v2_issues i ON i.issue_id=d.issue_id AND i.current_delivery_id=d.delivery_id
			JOIN bean_v2_plans p ON p.project_id=i.project_id AND p.revision=i.plan_revision
			JOIN bean_v2_runs r ON r.run_id=d.run_id AND r.issue_id=d.issue_id AND r.attempt=d.attempt
			LEFT JOIN bean_v2_work_notes n ON n.project_id=i.project_id AND n.issue_id=d.issue_id
				AND n.run_id=d.run_id AND n.created_by='worker'
				AND n.note_id='work_note_' || substring(d.delivery_id from length('delivery_') + 1)
			WHERE i.project_id=$1 AND d.delivery_id=$2 AND d.delivery_digest=$3
				AND i.status='accepted' AND d.accepted_by='owner' AND d.accepted_at IS NOT NULL
				AND p.approved_by='owner' AND p.status IN ('approved','superseded')
				AND r.kind='execute' AND r.status='completed'`, projectID, deliveryID, digest).Scan(
			&c.ProjectID, &c.PlanRevision, &c.PlanDigest, &c.IssueID, &c.RunID, &c.Attempt, &c.CompletionKey,
			&c.PatchText, &savedPatch, &checks, &c.Summary, &savedPayload, &noteID, &body)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(checks, &c.Checks); err != nil {
			return domain.BadArtifact
		}
		if body != nil {
			c.WorkNote = *body
		}
		patch, computedDigest, payload, err := c.Digests()
		exactDelivery, exactNote := c.EvidenceIDs()
		if err != nil || patch != savedPatch || computedDigest != digest || payload != savedPayload ||
			exactDelivery != deliveryID || (noteID != nil && *noteID != exactNote) {
			return domain.BadArtifact
		}
		if noteID == nil {
			return domain.Missing
		}
		out = domain.WorkflowWorkNote{
			ProjectID: c.ProjectID, DeliveryID: exactDelivery, DeliveryDigest: computedDigest,
			NoteID: exactNote, RunID: c.RunID, Body: c.WorkNote, BodySHA: domain.Hash([]byte(c.WorkNote)),
		}
		return nil
	})
	if err != nil {
		return domain.WorkflowWorkNote{}, err
	}
	return out, nil
}
