package postgres

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// AcceptWorkflowCombination signs the exact current reviewed inputs and
// successful check evidence. Each plan can have one signed combination.
func (s *Store) AcceptWorkflowCombination(ctx context.Context, actor string, request domain.WorkflowCombinationAcceptRequest) (domain.WorkflowCombinationAcceptance, error) {
	if actor != "owner" {
		return domain.WorkflowCombinationAcceptance{}, domain.Denied
	}
	if err := request.Validate(); err != nil {
		return domain.WorkflowCombinationAcceptance{}, err
	}
	receipt := domain.WorkflowCombinationAcceptance{WorkflowCombinationAcceptRequest: request, AcceptedBy: actor}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := lockWorkflowProject(ctx, tx, request.ProjectID); err != nil {
			return err
		}
		var evidence domain.WorkflowCombinationEvidence
		var checksPassed bool
		var acceptedBy *string
		var acceptedAt *time.Time
		err := tx.QueryRow(ctx, `SELECT evidence_json, checks_passed, accepted_by, accepted_at FROM bean_v2_combination_evidence
			WHERE project_id=$1 AND plan_revision=$2 AND evidence_sha256=$3 FOR UPDATE`,
			request.ProjectID, request.PlanRevision, request.EvidenceDigest).Scan(&evidence, &checksPassed, &acceptedBy, &acceptedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		digest, err := evidence.Digest()
		passed := !slices.ContainsFunc(evidence.Checks, func(check domain.WorkflowCheckResult) bool { return check.Exit != 0 })
		if err != nil || request.EvidenceDigest != digest || request.ProjectID != evidence.ProjectID || request.PlanRevision != evidence.PlanRevision || checksPassed != passed {
			return domain.BadArtifact
		}
		if request.PlanDigest != evidence.PlanDigest || request.CombinedPatchSHA256 != evidence.CombinedPatchSHA256 {
			return domain.Stale
		}
		if !checksPassed {
			return domain.WrongState
		}
		snapshot, err := workflowCombinationSnapshot(ctx, tx, request.ProjectID, request.PlanRevision, request.PlanDigest)
		if err != nil {
			return err
		}
		if err := verifyWorkflowCombinationEvidence(evidence, snapshot); err != nil {
			return err
		}
		if acceptedAt != nil {
			if acceptedBy == nil || *acceptedBy != actor || acceptedAt.IsZero() {
				return domain.BadArtifact
			}
			receipt.AcceptedAt = *acceptedAt
			return nil
		}
		if err := requireUnsignedWorkflowCombination(ctx, tx, request.ProjectID, request.PlanRevision); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `UPDATE bean_v2_combination_evidence SET accepted_by='owner', accepted_at=statement_timestamp()
			WHERE project_id=$1 AND plan_revision=$2 AND evidence_sha256=$3 RETURNING accepted_at`,
			request.ProjectID, request.PlanRevision, request.EvidenceDigest).Scan(&receipt.AcceptedAt)
	})
	if err != nil {
		return domain.WorkflowCombinationAcceptance{}, err
	}
	receipt.AcceptedAt = receipt.AcceptedAt.UTC()
	return receipt, nil
}

func requireUnsignedWorkflowCombination(ctx context.Context, tx pgx.Tx, projectID string, revision int) error {
	var signed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bean_v2_combination_evidence
		WHERE project_id=$1 AND plan_revision=$2 AND accepted_at IS NOT NULL)`, projectID, revision).Scan(&signed); err != nil {
		return err
	}
	if signed {
		return domain.WrongState
	}
	return nil
}
