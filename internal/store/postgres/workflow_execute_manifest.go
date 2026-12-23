package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// ReadWorkflowExecuteManifest reads the assigned issue's frozen input
// selections without editing the ledger or charging a knowledge read.
func (s *Store) ReadWorkflowExecuteManifest(ctx context.Context, ticket, projectID string, request domain.WorkflowStartRequest, admit func(domain.WorkflowClaimScope) bool) (domain.WorkflowExecuteManifest, error) {
	if err := validateWorkflowExecutionRequest(ticket, projectID, request, admit); err != nil {
		return domain.WorkflowExecuteManifest{}, err
	}
	var manifest domain.WorkflowExecuteManifest
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		execution, err := lockWorkflowExecution(ctx, tx, ticket, projectID, request, admit)
		if err != nil {
			return err
		}
		if !execution.running() {
			return domain.WrongState
		}
		issue := execution.issue
		parentKey, parentTitle := issue.ParentIssueKey, ""
		if parentKey != "" {
			for _, candidate := range execution.plan.Spec.Issues {
				if candidate.IssueKey == parentKey {
					parentTitle = candidate.Title
					break
				}
			}
			if parentTitle == "" {
				return domain.BadArtifact
			}
		}
		manifest = domain.WorkflowExecuteManifest{
			WorkflowStartReceipt: execution.receipt,
			IssueKey:             issue.IssueKey,
			ParentIssueKey:       parentKey,
			ParentTitle:          parentTitle,
			Title:                issue.Title,
			Role:                 issue.Role,
			WritePaths:           issue.WritePaths,
			ChecksResolved:       issue.ChecksResolved,
			KnowledgeManifest:    issue.KnowledgeManifest,
			UpstreamDeliveries:   append([]domain.WorkflowUpstreamDelivery{}, execution.pins...),
		}
		return nil
	})
	if err != nil {
		return domain.WorkflowExecuteManifest{}, err
	}
	return manifest, nil
}
