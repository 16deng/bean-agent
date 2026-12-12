package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// ReadWorkflowReviewInput returns evidence only to the admitted, independent
// reviewer of the current target. It does not start or refresh the review.
func (s *Store) ReadWorkflowReviewInput(ctx context.Context, ticket, projectID string, request domain.WorkflowReviewStartRequest, admit func(domain.WorkflowClaimScope) bool) (domain.WorkflowReviewInput, error) {
	if err := validateWorkflowReviewAccess(ticket, projectID, admit); err != nil {
		return domain.WorkflowReviewInput{}, err
	}
	if err := request.Validate(); err != nil {
		return domain.WorkflowReviewInput{}, err
	}
	var input domain.WorkflowReviewInput
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		review, err := lockAssignedWorkflowReview(ctx, tx, ticket, projectID, request, admit)
		if err != nil {
			return err
		}
		if !review.running() {
			return domain.WrongState
		}
		issue := review.issue
		input = domain.WorkflowReviewInput{
			WorkflowReviewStartReceipt: review.startReceipt(),
			IssueKey:                   issue.IssueKey,
			Title:                      issue.Title,
			Role:                       review.reviewer,
			ChecksResolved:             issue.ChecksResolved,
			KnowledgeManifest:          issue.KnowledgeManifest,
		}
		// The issue and target are already locked. Match the materialized
		// inputs to the approved plan before disclosing any evidence.
		var checksJSON []byte
		err = tx.QueryRow(ctx, `SELECT d.patch_text,d.patch_sha256,d.checks_json,d.summary
			FROM bean_v2_deliveries d JOIN bean_v2_issues i USING (issue_id)
			WHERE d.delivery_id=$1 AND d.delivery_digest=$2 AND i.issue_id=$3
			AND i.title COLLATE "C"=$4 AND i.checks_json=$5 AND i.knowledge_manifest IS NOT DISTINCT FROM $6`,
			input.TargetDeliveryID, input.TargetDeliveryDigest, input.IssueID, input.Title, input.ChecksResolved, input.KnowledgeManifest).
			Scan(&input.PatchText, &input.PatchSHA, &checksJSON, &input.Summary)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.BadArtifact
		}
		if err != nil {
			return err
		}
		if json.Unmarshal(checksJSON, &input.Checks) != nil {
			return domain.BadArtifact
		}
		return input.ValidateEvidence()
	})
	if err != nil {
		return domain.WorkflowReviewInput{}, err
	}
	return input, nil
}
