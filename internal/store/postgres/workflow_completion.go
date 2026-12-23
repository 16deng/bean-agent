package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// CompleteWorkflowExecute records one result. The trusted patch validator checks
// the approved base and write scope while the project and device locks are held.
func (s *Store) CompleteWorkflowExecute(ctx context.Context, ticket string, completion domain.WorkflowExecuteCompletion,
	validatePatch func(base string, scope []string, patch string) error) (domain.WorkflowCompletionReceipt, error) {
	if !domain.ValidDigest(ticket) {
		return domain.WorkflowCompletionReceipt{}, domain.InvalidDeviceTicket
	}
	if validatePatch == nil {
		return domain.WorkflowCompletionReceipt{}, domain.Denied
	}
	patch, delivery, payload, err := completion.Digests()
	if err != nil {
		return domain.WorkflowCompletionReceipt{}, err
	}
	c := completion
	deliveryID, workNoteID := c.EvidenceIDs()
	receipt := domain.WorkflowCompletionReceipt{
		ProjectID: c.ProjectID, PlanRevision: c.PlanRevision, PlanDigest: c.PlanDigest,
		IssueID: c.IssueID, RunID: c.RunID, Attempt: c.Attempt, CompletionKey: c.CompletionKey,
		PayloadSHA: payload, DeliveryDigest: delivery, DeliveryID: deliveryID, WorkNoteID: workNoteID,
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		device, generation, err := lockWorkflowDevice(ctx, tx, ticket)
		if err != nil {
			return err
		}
		if err := lockWorkflowProject(ctx, tx, c.ProjectID); err != nil {
			return err
		}
		plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, c.ProjectID, c.PlanRevision))
		if err != nil {
			return err
		}
		if plan.Digest != c.PlanDigest || plan.ApprovedBy == nil ||
			(plan.Status != "approved" && plan.Status != "superseded") {
			return domain.Stale
		}
		var worker, harness *string
		var issueKey, issueStatus, runStatus string
		var writePaths []string
		var checksJSON []byte
		err = tx.QueryRow(ctx, `SELECT i.issue_key,i.status,r.status,r.worker_device,r.harness,i.write_paths,i.checks_json
			FROM bean_v2_runs r JOIN bean_v2_issues i USING(issue_id)
			WHERE i.project_id=$1 AND i.plan_revision=$2 AND i.issue_id=$3 AND r.run_id=$4 AND r.attempt=$5
				AND r.kind='execute' FOR UPDATE OF i,r`, c.ProjectID, c.PlanRevision, c.IssueID, c.RunID, c.Attempt).
			Scan(&issueKey, &issueStatus, &runStatus, &worker, &harness, &writePaths, &checksJSON)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		lifecycle := device + ":" + generation
		if worker == nil || *worker != lifecycle || harness == nil || !domain.ValidRequestKey(*harness) {
			return domain.Denied
		}

		var storedID, key, storedPayload, storedDelivery string
		err = tx.QueryRow(ctx, `SELECT delivery_id,completion_key,payload_sha256,delivery_digest
			FROM bean_v2_deliveries WHERE run_id=$1 AND attempt=$2`, c.RunID, c.Attempt).
			Scan(&storedID, &key, &storedPayload, &storedDelivery)
		if err == nil {
			if key != c.CompletionKey || storedPayload != payload {
				return domain.KeyConflict
			}
			if storedID != deliveryID || storedDelivery != delivery {
				return domain.BadArtifact
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		late := runStatus == "needs_check" || (runStatus == "running" && plan.Status == "superseded")
		if !late && (runStatus != "running" || issueStatus != "running") {
			return domain.WrongState
		}
		if !late {
			var laterRun bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bean_v2_runs WHERE issue_id=$1 AND attempt>$2)`,
				c.IssueID, c.Attempt).Scan(&laterRun); err != nil {
				return err
			}
			if laterRun {
				return domain.WrongState
			}
		}
		var approvedChecks domain.WorkflowChecks
		if json.Unmarshal(checksJSON, &approvedChecks) != nil || len(approvedChecks) != len(c.Checks) {
			return domain.BadArtifact
		}
		index := slices.IndexFunc(plan.Spec.Issues, func(issue domain.WorkflowIssueSpec) bool { return issue.IssueKey == issueKey })
		if index < 0 {
			return domain.BadArtifact
		}
		frozenIssue := plan.Spec.Issues[index]
		if !slices.Equal(writePaths, frozenIssue.WritePaths) || !slices.EqualFunc(approvedChecks, frozenIssue.ChecksResolved, slices.Equal[[]string]) {
			return domain.BadArtifact
		}
		passed := true
		for i, check := range c.Checks {
			if !slices.Equal(check.Argv, approvedChecks[i]) {
				return domain.BadArtifact
			}
			passed = passed && check.Exit == 0
		}
		if err := validatePatch(plan.Spec.BaseCommit, frozenIssue.WritePaths, c.PatchText); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO bean_v2_deliveries
			(delivery_id,issue_id,run_id,attempt,completion_key,payload_sha256,patch_text,patch_sha256,checks_json,summary,delivery_digest)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, receipt.DeliveryID, c.IssueID, c.RunID, c.Attempt,
			c.CompletionKey, payload, c.PatchText, patch, c.Checks, c.Summary, delivery); err != nil {
			return err
		}
		if receipt.WorkNoteID != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO bean_v2_work_notes(note_id,project_id,issue_id,run_id,body,created_by)
				VALUES ($1,$2,$3,$4,$5,'worker')`, receipt.WorkNoteID, c.ProjectID, c.IssueID, c.RunID, c.WorkNote); err != nil {
				return err
			}
		}
		if late {
			return nil
		}
		now := time.Now().UTC()
		if !passed {
			if _, err := tx.Exec(ctx, `UPDATE bean_v2_runs SET status='failed' WHERE run_id=$1`, c.RunID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE bean_v2_issues SET status='needs_check' WHERE issue_id=$1`, c.IssueID); err != nil {
				return err
			}
			if _, _, err := createInboxItemTx(ctx, tx, c.ProjectID, domain.InboxCreateRequest{
				IssueID: c.IssueID, Kind: domain.InboxKindRunFailed,
				DedupeKey: "run_fail:" + c.RunID,
				Title:     "Run failed: " + issueKey, Summary: "Execution checks failed; inspect and choose the next step.",
			}, now); err != nil {
				return err
			}
			_, err := wakeInboxItemsForIssueTx(ctx, tx, c.ProjectID, c.IssueID, now)
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE bean_v2_runs SET status='completed' WHERE run_id=$1`, c.RunID); err != nil {
			return err
		}
		nextState := "awaiting_accept"
		if plan.Spec.Reviewer != "" {
			nextState = "in_review"
		}
		if _, err := tx.Exec(ctx, `UPDATE bean_v2_issues SET status=$2,current_delivery_id=$3 WHERE issue_id=$1`,
			c.IssueID, nextState, receipt.DeliveryID); err != nil {
			return err
		}
		if nextState == "awaiting_accept" {
			if _, _, err := createInboxItemTx(ctx, tx, c.ProjectID, domain.InboxCreateRequest{
				IssueID: c.IssueID, Kind: domain.InboxKindAwaitingAccept,
				DedupeKey: "accept:" + c.IssueID + ":" + receipt.DeliveryID,
				Title:     "Ready to accept: " + issueKey, Summary: "Delivery passed checks and is ready for acceptance.",
			}, now); err != nil {
				return err
			}
		}
		return wakeDependentInboxItemsTx(ctx, tx, c.ProjectID, c.PlanRevision, issueKey, now)
	})
	if err != nil {
		return domain.WorkflowCompletionReceipt{}, err
	}
	return receipt, nil
}
