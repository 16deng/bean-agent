package postgres

import (
	"context"
	"errors"
	"slices"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// RecordWorkflowCombination persists the trusted runner's evidence. A new
// receipt requires the same reviewed inputs to remain current at commit time.
func (s *Store) RecordWorkflowCombination(ctx context.Context, actor string, evidence domain.WorkflowCombinationEvidence) (domain.WorkflowCombinationReceipt, error) {
	if actor != "owner" {
		return domain.WorkflowCombinationReceipt{}, domain.Denied
	}
	digest, err := evidence.Digest()
	if err != nil {
		return domain.WorkflowCombinationReceipt{}, err
	}
	receipt := domain.WorkflowCombinationReceipt{
		ProjectID: evidence.ProjectID, PlanRevision: evidence.PlanRevision, PlanDigest: evidence.PlanDigest,
		CombinedPatchSHA256: evidence.CombinedPatchSHA256, EvidenceDigest: digest,
		ChecksPassed: !slices.ContainsFunc(evidence.Checks, func(check domain.WorkflowCheckResult) bool { return check.Exit != 0 }),
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := lockWorkflowProject(ctx, tx, evidence.ProjectID); err != nil {
			return err
		}
		var previous domain.WorkflowCombinationEvidence
		var checksPassed bool
		err := tx.QueryRow(ctx, `SELECT evidence_json, checks_passed, recorded_at FROM bean_v2_combination_evidence
			WHERE project_id=$1 AND plan_revision=$2 AND evidence_sha256=$3`, evidence.ProjectID, evidence.PlanRevision, digest).
			Scan(&previous, &checksPassed, &receipt.RecordedAt)
		if err == nil {
			hash, err := previous.Digest()
			if err != nil || hash != digest || checksPassed != receipt.ChecksPassed {
				return domain.BadArtifact
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		snapshot, err := workflowCombinationSnapshot(ctx, tx, evidence.ProjectID, evidence.PlanRevision, evidence.PlanDigest)
		if err != nil {
			return err
		}
		if err := verifyWorkflowCombinationEvidence(evidence, snapshot); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO bean_v2_combination_evidence
			(project_id, plan_revision, evidence_sha256, evidence_json, checks_passed, recorded_by, recorded_at)
			VALUES ($1,$2,$3,$4,$5,'owner',statement_timestamp()) RETURNING recorded_at`,
			evidence.ProjectID, evidence.PlanRevision, digest, evidence, receipt.ChecksPassed).Scan(&receipt.RecordedAt)
	})
	if err != nil {
		return domain.WorkflowCombinationReceipt{}, err
	}
	receipt.RecordedAt = receipt.RecordedAt.UTC()
	return receipt, nil
}

func verifyWorkflowCombinationEvidence(evidence domain.WorkflowCombinationEvidence, snapshot domain.WorkflowCombination) error {
	if snapshot.BaseCommit != evidence.BaseCommit || len(snapshot.Inputs) != len(evidence.Sources) {
		return domain.Stale
	}
	for i, input := range snapshot.Inputs {
		if evidence.Sources[i] != input.Source() {
			return domain.Stale
		}
	}
	checks := snapshot.ChecksInOrder()
	if len(checks) != len(evidence.Checks) {
		return domain.BadArtifact
	}
	for i, argv := range checks {
		if !slices.Equal(argv, evidence.Checks[i].Argv) {
			return domain.BadArtifact
		}
	}
	return nil
}
