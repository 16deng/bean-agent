package postgres

import (
	"context"
	"errors"
	"slices"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// ClaimWorkflowReview assigns the current review to an independently admitted
// Device. Admission and assignment share the Device ledger and project locks.
func (s *Store) ClaimWorkflowReview(ctx context.Context, ticket, projectID string, request domain.WorkflowReviewClaimRequest, admit func(domain.WorkflowClaimScope) bool) (domain.WorkflowReviewClaimReceipt, error) {
	if err := validateWorkflowReviewAccess(ticket, projectID, admit); err != nil {
		return domain.WorkflowReviewClaimReceipt{}, err
	}
	if err := request.Validate(); err != nil {
		return domain.WorkflowReviewClaimReceipt{}, err
	}
	var receipt domain.WorkflowReviewClaimReceipt
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		review, err := lockWorkflowReview(ctx, tx, ticket, projectID, request, "", admit)
		if err != nil {
			return err
		}
		receipt = review.receipt

		switch review.runStatus {
		case "claimed":
			if !review.assignedToCaller() {
				return domain.WrongState
			}
			return nil
		case "queued":
			if review.assigned != nil || review.harness != nil {
				return domain.WrongState
			}
			_, err := tx.Exec(ctx, `UPDATE bean_v2_runs SET worker_device=$2,harness=$3,status='claimed' WHERE run_id=$1`,
				request.RunID, review.lifecycle, request.Harness)
			return err
		default:
			return domain.WrongState
		}
	})
	if err != nil {
		return domain.WorkflowReviewClaimReceipt{}, err
	}
	return receipt, nil
}

func validateWorkflowReviewAccess(ticket, projectID string, admit func(domain.WorkflowClaimScope) bool) error {
	if admit == nil {
		return domain.Denied
	}
	if !domain.ValidDigest(ticket) {
		return domain.InvalidDeviceTicket
	}
	if !domain.ValidProjectID(projectID) {
		return domain.Invalid
	}
	return nil
}

type lockedWorkflowReview struct {
	receipt      domain.WorkflowReviewClaimReceipt
	issue        domain.WorkflowIssueSpec
	reviewer     string
	lifecycle    string
	runStatus    string
	assigned     *string
	harness      *string
	hasHeartbeat bool
}

func (r lockedWorkflowReview) assignedToCaller() bool {
	return r.assigned != nil && *r.assigned == r.lifecycle && r.harness != nil && *r.harness == r.receipt.Harness
}

// lockWorkflowReview validates the current target with the Device ledger and
// project locked. Start supplies the Git base returned by Claim.
func lockWorkflowReview(ctx context.Context, tx pgx.Tx, ticket, projectID string, request domain.WorkflowReviewClaimRequest, baseCommit string, admit func(domain.WorkflowClaimScope) bool) (lockedWorkflowReview, error) {
	review := lockedWorkflowReview{receipt: domain.WorkflowReviewClaimReceipt{WorkflowClaimReceipt: domain.WorkflowClaimReceipt{
		ProjectID: projectID, PlanRevision: request.Revision, PlanDigest: request.Digest,
		RunID: request.RunID, Attempt: request.Attempt, Harness: request.Harness, Kind: "review", Status: "claimed",
		WritePaths: []string{},
	}}}
	receipt := &review.receipt
	device, generation, err := lockWorkflowDevice(ctx, tx, ticket)
	if err != nil {
		return review, err
	}
	receipt.Device, receipt.Generation = device, generation
	review.lifecycle = device + ":" + generation
	if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
		return review, err
	}
	plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, projectID, request.Revision))
	if errors.Is(err, domain.Missing) || (err == nil && (plan.Status != "approved" || plan.ApprovedBy == nil || *plan.ApprovedBy != "owner" ||
		plan.Digest != request.Digest || (baseCommit != "" && plan.Spec.BaseCommit != baseCommit))) {
		return review, domain.Stale
	}
	if err != nil {
		return review, err
	}
	if plan.Spec.Reviewer == "" {
		return review, domain.WrongState
	}
	receipt.BaseCommit = plan.Spec.BaseCommit

	var issueStatus, executionRole string
	var currentID, executor *string
	var dependencies, executionWritePaths []string
	var executionPins []domain.WorkflowUpstreamDelivery
	var decided, newerAttempt bool
	err = tx.QueryRow(ctx, `SELECT i.issue_id,i.issue_key,i.status,i.current_delivery_id,i.role,i.depends_on,i.write_paths,
		r.status,r.worker_device,r.harness,r.target_delivery_id,r.target_delivery_sha256,r.upstream_deliveries_json,
		r.last_heartbeat_at IS NOT NULL,
		e.run_id,e.attempt,e.worker_device,e.upstream_deliveries_json,
		(d.review_run_id IS NOT NULL OR d.review_verdict IS NOT NULL OR d.accepted_at IS NOT NULL
		 OR EXISTS(SELECT 1 FROM bean_v2_review_receipts WHERE run_id=r.run_id)),
		EXISTS(SELECT 1 FROM bean_v2_runs WHERE issue_id=i.issue_id AND attempt>r.attempt)
		FROM bean_v2_runs r JOIN bean_v2_issues i USING (issue_id)
		JOIN bean_v2_deliveries d ON d.issue_id=i.issue_id AND d.delivery_id=r.target_delivery_id
		 AND d.delivery_digest=r.target_delivery_sha256
		JOIN bean_v2_runs e ON e.run_id=d.run_id AND e.issue_id=d.issue_id AND e.attempt=d.attempt
		 AND e.kind='execute' AND e.status='completed'
		WHERE i.project_id=$1 AND i.plan_revision=$2 AND r.run_id=$3 AND r.attempt=$4 AND r.kind='review'
		FOR UPDATE OF i,r,d FOR SHARE OF e`, projectID, request.Revision, request.RunID, request.Attempt).
		Scan(&receipt.IssueID, &receipt.IssueKey, &issueStatus, &currentID, &executionRole, &dependencies, &executionWritePaths,
			&review.runStatus, &review.assigned, &review.harness, &receipt.TargetDeliveryID, &receipt.TargetDeliveryDigest,
			&receipt.UpstreamDeliveries, &review.hasHeartbeat,
			&receipt.TargetRunID, &receipt.TargetAttempt, &executor, &executionPins, &decided, &newerAttempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return review, domain.Missing
	}
	if err != nil {
		return review, err
	}
	if currentID == nil || *currentID != receipt.TargetDeliveryID ||
		receipt.TargetDeliveryID != request.DeliveryID || receipt.TargetDeliveryDigest != request.DeliveryDigest {
		return review, domain.Stale
	}
	if issueStatus != "in_review" || decided || newerAttempt {
		return review, domain.WrongState
	}
	if executor == nil || receipt.TargetAttempt != request.Attempt-1 {
		return review, domain.BadArtifact
	}
	if !independentWorkflowDevices(executor, &review.lifecycle) || !admit(domain.WorkflowClaimScope{
		ProjectID: projectID, Device: device, Generation: generation, Harness: request.Harness,
		Role: plan.Spec.Reviewer, Kind: receipt.Kind,
	}) {
		return review, domain.Denied
	}
	review.issue, err = frozenWorkflowIssue(plan, receipt.IssueKey, executionRole, executionWritePaths, dependencies)
	if err != nil {
		return review, err
	}
	review.reviewer = plan.Spec.Reviewer
	if !slices.Equal(executionPins, receipt.UpstreamDeliveries) {
		return review, domain.BadArtifact
	}
	if err := verifyWorkflowClaimPins(ctx, tx, projectID, request.Revision, plan.Spec.Acceptor, dependencies, receipt.UpstreamDeliveries); err != nil {
		return review, err
	}
	if receipt.UpstreamDeliveries == nil {
		receipt.UpstreamDeliveries = []domain.WorkflowUpstreamDelivery{}
	}
	if receipt.Validate(projectID, request) != nil {
		return review, domain.BadArtifact
	}
	return review, nil
}
