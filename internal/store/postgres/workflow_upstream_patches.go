package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// ReadWorkflowExecuteUpstreamPatches reads the running attempt's signed inputs
// in approved dependency order, including the inputs pinned by their own runs.
func (s *Store) ReadWorkflowExecuteUpstreamPatches(ctx context.Context, ticket, projectID string, request domain.WorkflowStartRequest, admit func(domain.WorkflowClaimScope) bool) ([]domain.WorkflowUpstreamPatch, error) {
	if err := validateWorkflowExecutionRequest(ticket, projectID, request, admit); err != nil {
		return nil, err
	}
	var patches []domain.WorkflowUpstreamPatch
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		execution, err := lockWorkflowExecution(ctx, tx, ticket, projectID, request, admit)
		if err != nil {
			return err
		}
		if !execution.running() {
			return domain.WrongState
		}
		patches, err = workflowUpstreamPatchClosure(ctx, tx, execution.plan, execution.pins)
		return err
	})
	if err != nil {
		return nil, err
	}
	return patches, nil
}

func workflowUpstreamPatchClosure(ctx context.Context, tx pgx.Tx, plan domain.WorkflowPlan, direct []domain.WorkflowUpstreamDelivery) ([]domain.WorkflowUpstreamPatch, error) {
	patches := make([]domain.WorkflowUpstreamPatch, 0, len(direct))
	if len(direct) == 0 {
		return patches, nil
	}
	ordered, err := plan.Spec.ExecutionOrder()
	if err != nil {
		return nil, domain.BadArtifact
	}
	pinned := make(map[string]domain.WorkflowUpstreamDelivery, len(direct))
	for _, pin := range direct {
		pinned[pin.IssueKey] = pin
	}
	// Every dependent names its pins before the reverse pass reaches their
	// issues. A shared ancestor can therefore be read once at one exact version.
	for _, issue := range slices.Backward(ordered) {
		pin, ok := pinned[issue.IssueKey]
		if !ok {
			continue
		}
		patch, parents, err := readWorkflowUpstreamPatch(ctx, tx, plan, issue, pin)
		if err != nil {
			return nil, err
		}
		for _, parent := range parents {
			if existing, ok := pinned[parent.IssueKey]; ok && existing != parent {
				return nil, domain.BadArtifact
			}
			pinned[parent.IssueKey] = parent
		}
		patches = append(patches, patch)
	}
	slices.Reverse(patches)
	return patches, nil
}

func readWorkflowUpstreamPatch(ctx context.Context, tx pgx.Tx, plan domain.WorkflowPlan, issue domain.WorkflowIssueSpec, pin domain.WorkflowUpstreamDelivery) (domain.WorkflowUpstreamPatch, []domain.WorkflowUpstreamDelivery, error) {
	var evidence domain.WorkflowDeliveryEvidence
	var patchSHA, role string
	var paths, dependencies []string
	var checksJSON, pinsJSON []byte
	// Each pin has passed the acceptance check under the same project lock.
	// Read its actual completed execute run, including its own frozen pins.
	err := tx.QueryRow(ctx, `SELECT i.role,i.write_paths,i.depends_on,d.patch_text,d.patch_sha256,d.summary,d.checks_json,r.upstream_deliveries_json
		FROM bean_v2_issues i JOIN bean_v2_plans p ON p.project_id=i.project_id AND p.revision=i.plan_revision
		JOIN bean_v2_deliveries d USING(issue_id)
		JOIN bean_v2_runs r ON r.run_id=d.run_id AND r.issue_id=d.issue_id AND r.attempt=d.attempt
		WHERE i.project_id=$1 AND i.plan_revision=$2 AND p.digest=$3 AND i.issue_key=$4
			AND d.delivery_id=$5 AND d.delivery_digest=$6 AND r.kind='execute' AND r.status='completed'`,
		plan.ProjectID, plan.Revision, plan.Digest, issue.IssueKey, pin.DeliveryID, pin.Digest).
		Scan(&role, &paths, &dependencies, &evidence.PatchText, &patchSHA, &evidence.Summary, &checksJSON, &pinsJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.WorkflowUpstreamPatch{}, nil, domain.BadArtifact
	}
	if err != nil {
		return domain.WorkflowUpstreamPatch{}, nil, err
	}
	var parents []domain.WorkflowUpstreamDelivery
	if role != issue.Role || !slices.Equal(paths, issue.WritePaths) || !slices.Equal(dependencies, issue.DependsOn) ||
		json.Unmarshal(checksJSON, &evidence.Checks) != nil || json.Unmarshal(pinsJSON, &parents) != nil {
		return domain.WorkflowUpstreamPatch{}, nil, domain.BadArtifact
	}
	expectedPatch, expectedDelivery, err := evidence.Digests()
	if err != nil || expectedPatch != patchSHA || expectedDelivery != pin.Digest {
		return domain.WorkflowUpstreamPatch{}, nil, domain.BadArtifact
	}
	if err := verifyWorkflowClaimPins(ctx, tx, plan.ProjectID, plan.Revision, plan.Spec.Acceptor, issue.DependsOn, parents); err != nil {
		return domain.WorkflowUpstreamPatch{}, nil, err
	}
	return domain.WorkflowUpstreamPatch{WorkflowUpstreamDelivery: pin, PatchSHA: patchSHA, PatchText: evidence.PatchText}, parents, nil
}
