package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// StartWorkflowExecute enters running once for the assigned, still admitted
// Device. A replay does not refresh the heartbeat or transfer the assignment.
func (s *Store) StartWorkflowExecute(ctx context.Context, ticket, projectID string, request domain.WorkflowStartRequest, admit func(domain.WorkflowClaimScope) bool) (domain.WorkflowStartReceipt, error) {
	if err := validateWorkflowExecutionRequest(ticket, projectID, request, admit); err != nil {
		return domain.WorkflowStartReceipt{}, err
	}
	var receipt domain.WorkflowStartReceipt
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		execution, err := lockWorkflowExecution(ctx, tx, ticket, projectID, request, admit)
		if err != nil {
			return err
		}
		receipt = execution.receipt
		switch {
		case execution.running():
			return nil
		case execution.runStatus == "claimed" && execution.issueStatus == "ready" && !execution.hasHeartbeat:
			if _, err := tx.Exec(ctx, `UPDATE bean_v2_runs SET status='running',last_heartbeat_at=statement_timestamp()
				WHERE run_id=$1`, request.RunID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE bean_v2_issues SET status='running' WHERE issue_id=$1`, receipt.IssueID)
			return err
		default:
			return domain.WrongState
		}
	})
	if err != nil {
		return domain.WorkflowStartReceipt{}, err
	}
	return receipt, nil
}

func validateWorkflowExecutionRequest(ticket, projectID string, request domain.WorkflowStartRequest, admit func(domain.WorkflowClaimScope) bool) error {
	if admit == nil {
		return domain.Denied
	}
	if !domain.ValidDigest(ticket) {
		return domain.InvalidDeviceTicket
	}
	if !domain.ValidProjectID(projectID) || request.Validate() != nil {
		return domain.Invalid
	}
	return nil
}

type lockedWorkflowExecution struct {
	receipt      domain.WorkflowStartReceipt
	plan         domain.WorkflowPlan
	issue        domain.WorkflowIssueSpec
	pins         []domain.WorkflowUpstreamDelivery
	issueStatus  string
	runStatus    string
	hasHeartbeat bool
}

func (e lockedWorkflowExecution) running() bool {
	return e.runStatus == "running" && e.issueStatus == "running" && e.hasHeartbeat
}

// Keep the authority checks and lock order shared between the start and
// heartbeat transitions.
func lockWorkflowExecution(ctx context.Context, tx pgx.Tx, ticket, projectID string, request domain.WorkflowStartRequest, admit func(domain.WorkflowClaimScope) bool) (lockedWorkflowExecution, error) {
	var execution lockedWorkflowExecution
	device, generation, err := lockWorkflowDevice(ctx, tx, ticket)
	if err != nil {
		return execution, err
	}
	if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
		return execution, err
	}
	plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, projectID, request.Revision))
	if errors.Is(err, domain.Missing) || (err == nil &&
		(plan.Status != "approved" || plan.Digest != request.Digest || plan.Spec.BaseCommit != request.BaseCommit)) {
		return execution, domain.Stale
	}
	if err != nil {
		return execution, err
	}

	var issueID, issueKey, role string
	var workerDevice, harness *string
	var paths, dependencies []string
	var pins []domain.WorkflowUpstreamDelivery
	err = tx.QueryRow(ctx, `SELECT i.issue_id,i.issue_key,i.role,i.status,i.write_paths,i.depends_on,
		r.status,r.worker_device,r.harness,r.upstream_deliveries_json,r.last_heartbeat_at IS NOT NULL
		FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
		WHERE i.project_id=$1 AND i.plan_revision=$2 AND r.run_id=$3 AND r.attempt=$4
			AND r.kind='execute' FOR UPDATE OF i,r`, projectID, request.Revision, request.RunID, request.Attempt).
		Scan(&issueID, &issueKey, &role, &execution.issueStatus, &paths, &dependencies,
			&execution.runStatus, &workerDevice, &harness, &pins, &execution.hasHeartbeat)
	if errors.Is(err, pgx.ErrNoRows) {
		return execution, domain.Missing
	}
	if err != nil {
		return execution, err
	}
	if workerDevice == nil || *workerDevice != device+":"+generation || harness == nil || *harness != request.Harness {
		return execution, domain.Denied
	}
	frozen, err := frozenWorkflowIssue(plan, issueKey, role, paths, dependencies)
	if err != nil {
		return execution, err
	}
	if !admit(domain.WorkflowClaimScope{
		ProjectID: projectID, Device: device, Generation: generation, Harness: request.Harness, Role: role, Kind: "execute",
	}) {
		return execution, domain.Denied
	}
	if err := verifyWorkflowClaimPins(ctx, tx, projectID, request.Revision, plan.Spec.Acceptor, dependencies, pins); err != nil {
		return execution, err
	}
	if err := verifyLatestWorkflowAttempt(ctx, tx, issueID, request.Attempt); err != nil {
		return execution, err
	}
	execution.receipt = domain.WorkflowStartReceipt{
		ProjectID: projectID, PlanRevision: request.Revision, PlanDigest: request.Digest, IssueID: issueID,
		RunID: request.RunID, Attempt: request.Attempt, Harness: request.Harness, BaseCommit: request.BaseCommit, Status: "running",
	}
	execution.plan, execution.issue, execution.pins = plan, frozen, pins
	return execution, nil
}
