package postgres

import (
	"context"
	"errors"
	"slices"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// ClaimWorkflowRun assigns a reserved execute attempt to one admitted device lifecycle.
// The trusted policy is evaluated with the ledger and project locks held.
func (s *Store) ClaimWorkflowRun(ctx context.Context, ticket, projectID string, request domain.WorkflowClaimRequest, admit func(domain.WorkflowClaimScope) bool) (domain.WorkflowClaimReceipt, error) {
	if admit == nil {
		return domain.WorkflowClaimReceipt{}, domain.Denied
	}
	if !domain.ValidDigest(ticket) {
		return domain.WorkflowClaimReceipt{}, domain.InvalidDeviceTicket
	}
	if !domain.ValidProjectID(projectID) {
		return domain.WorkflowClaimReceipt{}, domain.Invalid
	}
	if err := request.Validate(); err != nil {
		return domain.WorkflowClaimReceipt{}, err
	}

	receipt := domain.WorkflowClaimReceipt{
		ProjectID: projectID, PlanRevision: request.Revision, PlanDigest: request.Digest,
		RunID: request.RunID, Harness: request.Harness,
	}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Fence revocation and replacement before entering the project transaction.
		device, generation, err := lockWorkflowDevice(ctx, tx, ticket)
		if err != nil {
			return err
		}
		receipt.Device, receipt.Generation = device, generation
		lifecycle := device + ":" + generation

		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}
		plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, projectID, request.Revision))
		if errors.Is(err, domain.Missing) || (err == nil && (plan.Status != "approved" || plan.Digest != request.Digest)) {
			return domain.Stale
		}
		if err != nil {
			return err
		}
		receipt.BaseCommit = plan.Spec.BaseCommit

		var issueStatus, role string
		var workerDevice, harness *string
		var dependencies []string
		err = tx.QueryRow(ctx, `SELECT i.issue_id,i.issue_key,i.status,i.role,i.write_paths,i.depends_on,
			r.attempt, r.kind, r.status, r.worker_device, r.harness, r.upstream_deliveries_json
			FROM bean_v2_issues i JOIN bean_v2_runs r USING (issue_id)
			WHERE i.project_id=$1 AND i.plan_revision=$2 AND r.run_id=$3 FOR UPDATE OF i, r`,
			projectID, request.Revision, request.RunID).Scan(&receipt.IssueID, &receipt.IssueKey, &issueStatus, &role, &receipt.WritePaths, &dependencies,
			&receipt.Attempt, &receipt.Kind, &receipt.Status, &workerDevice, &harness, &receipt.UpstreamDeliveries)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if receipt.Kind != "execute" {
			return domain.WrongState
		}
		if err := verifyFrozenWorkflowScope(plan, receipt.IssueKey, role, receipt.WritePaths, dependencies); err != nil {
			return err
		}
		if !admit(domain.WorkflowClaimScope{
			ProjectID: projectID, Device: receipt.Device, Generation: receipt.Generation,
			Harness: request.Harness, Role: role, Kind: receipt.Kind,
		}) {
			return domain.Denied
		}
		if issueStatus != "ready" {
			return domain.WrongState
		}
		if err := verifyWorkflowClaimPins(ctx, tx, projectID, request.Revision, plan.Spec.Acceptor, dependencies, receipt.UpstreamDeliveries); err != nil {
			return err
		}
		if err := verifyLatestWorkflowAttempt(ctx, tx, receipt.IssueID, receipt.Attempt); err != nil {
			return err
		}
		switch receipt.Status {
		case "claimed":
			if workerDevice == nil || *workerDevice != lifecycle || harness == nil || *harness != request.Harness {
				return domain.WrongState
			}
		case "queued":
			if workerDevice != nil || harness != nil {
				return domain.WrongState
			}
			if err := tx.QueryRow(ctx, `UPDATE bean_v2_runs SET worker_device=$2, harness=$3, status='claimed'
				WHERE run_id=$1 RETURNING status`, request.RunID, lifecycle, request.Harness).Scan(&receipt.Status); err != nil {
				return err
			}
		default:
			return domain.WrongState
		}
		if receipt.WritePaths == nil {
			receipt.WritePaths = []string{}
		}
		if receipt.UpstreamDeliveries == nil {
			receipt.UpstreamDeliveries = []domain.WorkflowUpstreamDelivery{}
		}
		if err := receipt.Validate(projectID, request); err != nil {
			return domain.BadArtifact
		}
		return nil
	})
	if err != nil {
		return domain.WorkflowClaimReceipt{}, err
	}
	return receipt, nil
}

func verifyFrozenWorkflowScope(plan domain.WorkflowPlan, issueKey, role string, writePaths, dependencies []string) error {
	_, err := frozenWorkflowIssue(plan, issueKey, role, writePaths, dependencies)
	return err
}

func frozenWorkflowIssue(plan domain.WorkflowPlan, issueKey, role string, writePaths, dependencies []string) (domain.WorkflowIssueSpec, error) {
	index := slices.IndexFunc(plan.Spec.Issues, func(issue domain.WorkflowIssueSpec) bool { return issue.IssueKey == issueKey })
	if index < 0 {
		return domain.WorkflowIssueSpec{}, domain.BadArtifact
	}
	frozen := plan.Spec.Issues[index]
	if role != frozen.Role || !slices.Equal(writePaths, frozen.WritePaths) || !slices.Equal(dependencies, frozen.DependsOn) {
		return domain.WorkflowIssueSpec{}, domain.BadArtifact
	}
	return frozen, nil
}

func verifyLatestWorkflowAttempt(ctx context.Context, tx pgx.Tx, issueID string, attempt int) error {
	var newerAttempt bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bean_v2_runs WHERE issue_id=$1 AND attempt>$2)`,
		issueID, attempt).Scan(&newerAttempt); err != nil {
		return err
	}
	if newerAttempt {
		return domain.WrongState
	}
	return nil
}

func verifyWorkflowClaimPins(ctx context.Context, tx pgx.Tx, projectID string, revision int, acceptor string, dependencies []string, pins []domain.WorkflowUpstreamDelivery) error {
	if len(pins) != len(dependencies) {
		return domain.BadArtifact
	}
	if len(pins) == 0 {
		return nil
	}
	for i, pin := range pins {
		if pin.IssueKey != dependencies[i] || !domain.ValidRequestKey(pin.DeliveryID) || !domain.ValidDigest(pin.Digest) {
			return domain.BadArtifact
		}
	}
	// Verify the stored, signed deliveries. A later candidate must never
	// silently replace the inputs that were pinned at dispatch.
	var signed int
	if err := tx.QueryRow(ctx, `SELECT count(*)
		FROM jsonb_to_recordset($3::jsonb) AS pin(issue_key text,delivery_id text,delivery_digest text)
		JOIN bean_v2_issues i ON i.project_id=$1 AND i.plan_revision=$2 AND i.issue_key=pin.issue_key AND i.status='accepted'
		JOIN bean_v2_deliveries d ON d.issue_id=i.issue_id AND d.delivery_id=pin.delivery_id AND d.delivery_digest=pin.delivery_digest
		WHERE d.accepted_at IS NOT NULL AND (d.accepted_by='owner' OR ($4='main' AND d.accepted_by='main'))`,
		projectID, revision, pins, acceptor).Scan(&signed); err != nil {
		return err
	}
	if signed != len(pins) {
		return domain.WrongState
	}
	return nil
}
