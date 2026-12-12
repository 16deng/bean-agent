package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// WorkflowCombination snapshots the currently approved, independently reviewed
// inputs. Git and check execution happen after the project transaction ends.
func (s *Store) WorkflowCombination(ctx context.Context, actor, projectID string, revision int, digest string) (domain.WorkflowCombination, error) {
	if actor != "owner" {
		return domain.WorkflowCombination{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || revision < 1 || revision > math.MaxInt32 || !domain.ValidDigest(digest) {
		return domain.WorkflowCombination{}, domain.Invalid
	}
	var snapshot domain.WorkflowCombination
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}
		var err error
		snapshot, err = workflowCombinationSnapshot(ctx, tx, projectID, revision, digest)
		return err
	})
	if err != nil {
		return domain.WorkflowCombination{}, err
	}
	return snapshot, nil
}

// The caller holds the project lock through the read and any dependent write.
func workflowCombinationSnapshot(ctx context.Context, tx pgx.Tx, projectID string, revision int, digest string) (domain.WorkflowCombination, error) {
	plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, projectID, revision))
	if errors.Is(err, domain.Missing) {
		return domain.WorkflowCombination{}, domain.Stale
	}
	if err != nil {
		return domain.WorkflowCombination{}, err
	}
	if plan.Status != "approved" || plan.Digest != digest || plan.ApprovedBy == nil || *plan.ApprovedBy != "owner" {
		return domain.WorkflowCombination{}, domain.Stale
	}
	if plan.Spec.Reviewer == "" {
		return domain.WorkflowCombination{}, domain.ReviewRequired
	}
	issues, err := plan.Spec.ExecutionOrder()
	if err != nil {
		return domain.WorkflowCombination{}, domain.BadArtifact
	}
	snapshot := domain.WorkflowCombination{
		ProjectID: projectID, PlanRevision: revision, PlanDigest: digest, BaseCommit: plan.Spec.BaseCommit,
		ChecksResolved: plan.Spec.ChecksResolved, Inputs: make([]domain.WorkflowCombinationInput, 0, len(issues)),
	}
	previous := make(map[string]domain.WorkflowDelivery, len(issues))
	for _, issue := range issues {
		input, err := workflowCombinationInput(ctx, tx, plan, issue, previous)
		if err != nil {
			return domain.WorkflowCombination{}, err
		}
		snapshot.Inputs = append(snapshot.Inputs, input)
		previous[issue.IssueKey] = input.Delivery
	}
	return snapshot, nil
}

func workflowCombinationInput(ctx context.Context, tx pgx.Tx, plan domain.WorkflowPlan, issue domain.WorkflowIssueSpec, previous map[string]domain.WorkflowDelivery) (domain.WorkflowCombinationInput, error) {
	delivery := domain.WorkflowDelivery{
		ProjectID: plan.ProjectID, PlanRevision: plan.Revision, PlanDigest: plan.Digest, BaseCommit: plan.Spec.BaseCommit,
		IssueKey: issue.IssueKey, Current: true,
	}
	var reviewRunID, executor, acceptedBy *string
	var latestRunID string
	var checksJSON []byte
	var writePaths, dependencies []string
	var pins []domain.WorkflowUpstreamDelivery
	err := tx.QueryRow(ctx, `SELECT i.issue_id, i.status, i.write_paths, i.depends_on, r.run_id, r.attempt, r.worker_device,
		r.upstream_deliveries_json, d.delivery_id, d.patch_text, d.patch_sha256, d.checks_json, d.summary, d.delivery_digest,
		d.review_run_id, d.review_verdict, d.accepted_by, d.accepted_at,
		(SELECT last.run_id FROM bean_v2_runs last WHERE last.issue_id=i.issue_id ORDER BY last.attempt DESC LIMIT 1)
		FROM bean_v2_issues i JOIN bean_v2_deliveries d ON d.issue_id=i.issue_id AND d.delivery_id=i.current_delivery_id
		JOIN bean_v2_runs r ON r.run_id=d.run_id AND r.kind='execute' AND r.status='completed'
		WHERE i.project_id=$1 AND i.plan_revision=$2 AND i.issue_key=$3`, plan.ProjectID, plan.Revision, issue.IssueKey).Scan(
		&delivery.IssueID, &delivery.IssueStatus, &writePaths, &dependencies, &delivery.RunID, &delivery.Attempt, &executor,
		&pins, &delivery.DeliveryID, &delivery.PatchText, &delivery.PatchSHA, &checksJSON, &delivery.Summary, &delivery.DeliveryDigest,
		&reviewRunID, &delivery.ReviewVerdict, &acceptedBy, &delivery.AcceptedAt, &latestRunID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.WorkflowCombinationInput{}, domain.WrongState
	}
	if err != nil {
		return domain.WorkflowCombinationInput{}, err
	}
	if delivery.IssueStatus != "accepted" && delivery.IssueStatus != "awaiting_accept" {
		return domain.WorkflowCombinationInput{}, domain.WrongState
	}
	if reviewRunID == nil || latestRunID != *reviewRunID {
		return domain.WorkflowCombinationInput{}, domain.ReviewRequired
	}
	if err := checkWorkflowAcceptanceReview(ctx, tx, domain.WorkflowAcceptanceReceipt{
		IssueID: delivery.IssueID, Attempt: delivery.Attempt, DeliveryID: delivery.DeliveryID, DeliveryDigest: delivery.DeliveryDigest,
	}, reviewRunID, delivery.ReviewVerdict, executor); err != nil {
		return domain.WorkflowCombinationInput{}, err
	}
	if delivery.IssueStatus == "accepted" {
		if delivery.AcceptedAt == nil || acceptedBy == nil || (*acceptedBy != "owner" && *acceptedBy != plan.Spec.Acceptor) {
			return domain.WorkflowCombinationInput{}, domain.BadArtifact
		}
	} else if delivery.AcceptedAt != nil || acceptedBy != nil {
		return domain.WorkflowCombinationInput{}, domain.BadArtifact
	}
	if !slices.Equal(writePaths, issue.WritePaths) || !slices.Equal(dependencies, issue.DependsOn) || len(pins) != len(dependencies) ||
		json.Unmarshal(checksJSON, &delivery.Checks) != nil || len(delivery.Checks) != len(issue.ChecksResolved) {
		return domain.WorkflowCombinationInput{}, domain.BadArtifact
	}
	for i, pin := range pins {
		upstream := previous[dependencies[i]]
		if upstream.AcceptedAt == nil || pin.IssueKey != upstream.IssueKey || pin.DeliveryID != upstream.DeliveryID || pin.Digest != upstream.DeliveryDigest {
			return domain.WorkflowCombinationInput{}, domain.BadArtifact
		}
	}
	for i, check := range delivery.Checks {
		if check.Exit != 0 || !slices.Equal(check.Argv, issue.ChecksResolved[i]) {
			return domain.WorkflowCombinationInput{}, domain.BadArtifact
		}
	}
	if err := delivery.Validate(plan.ProjectID, delivery.DeliveryID); err != nil {
		return domain.WorkflowCombinationInput{}, err
	}
	return domain.WorkflowCombinationInput{
		Delivery: delivery, ReviewRunID: *reviewRunID, WritePaths: issue.WritePaths, ChecksResolved: issue.ChecksResolved,
	}, nil
}
