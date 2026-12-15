package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// ReadWorkflowKnowledgeLayer discloses one frozen layer after the corresponding
// charge commits. Every successful call spends bytes from the same attempt's budget.
func (s *Store) ReadWorkflowKnowledgeLayer(ctx context.Context, ticket string, r domain.WorkflowKnowledgeRequest) (domain.WorkflowKnowledgeLayer, error) {
	if !domain.ValidDigest(ticket) {
		return domain.WorkflowKnowledgeLayer{}, domain.InvalidDeviceTicket
	}
	if err := r.Validate(); err != nil {
		return domain.WorkflowKnowledgeLayer{}, err
	}
	var result domain.WorkflowKnowledgeLayer
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Use the same lock order as claim and completion to fence revocation,
		// plan supersession and attempt transitions through commit.
		device, generation, err := lockWorkflowDevice(ctx, tx, ticket)
		if err != nil {
			return err
		}
		if err := lockWorkflowProject(ctx, tx, r.ProjectID); err != nil {
			return err
		}
		var issueKey string
		var manifestJSON []byte
		var worker, harness *string
		var current bool
		err = tx.QueryRow(ctx, `SELECT i.issue_key, COALESCE(i.knowledge_manifest, 'null'::jsonb), r.worker_device, r.harness,
			r.status='running' AND ((r.kind='execute' AND i.status='running') OR
				(r.kind='review' AND i.status='in_review' AND i.current_delivery_id IS NOT NULL AND i.current_delivery_id=r.target_delivery_id))
			AND NOT EXISTS (SELECT 1 FROM bean_v2_runs newer WHERE newer.issue_id=i.issue_id AND newer.attempt>r.attempt)
			FROM bean_v2_runs r JOIN bean_v2_issues i USING (issue_id)
			WHERE i.project_id=$1 AND i.plan_revision=$2 AND i.issue_id=$3 AND r.run_id=$4 AND r.attempt=$5
			FOR UPDATE OF i,r`, r.ProjectID, r.PlanRevision, r.IssueID, r.RunID, r.Attempt).
			Scan(&issueKey, &manifestJSON, &worker, &harness, &current)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if worker == nil || *worker != device+":"+generation || harness == nil || !domain.ValidRequestKey(*harness) {
			return domain.Denied
		}
		if !current {
			return domain.WrongState
		}
		plan, err := scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, r.ProjectID, r.PlanRevision))
		if err != nil {
			return err
		}
		if plan.Status != "approved" || plan.ApprovedBy == nil || *plan.ApprovedBy != "owner" || plan.Digest != r.PlanDigest {
			return domain.Stale
		}
		index := slices.IndexFunc(plan.Spec.Issues, func(issue domain.WorkflowIssueSpec) bool { return issue.IssueKey == issueKey })
		if index < 0 {
			return domain.BadArtifact
		}
		manifest := plan.Spec.Issues[index].KnowledgeManifest
		var materialized *domain.KnowledgeManifest
		if json.Unmarshal(manifestJSON, &materialized) != nil || !reflect.DeepEqual(manifest, materialized) {
			return domain.BadArtifact
		}
		if manifest == nil {
			return domain.Missing
		}
		entry, ok := manifest.Entry(r.Note.Alias)
		if !ok || entry.ProjectMarkdownReceipt != r.Note || entry.LayerHash(r.Level) == "" {
			return domain.Missing
		}

		layer, err := readSharedWorkflowLayer(ctx, tx, r, entry.LayerHash(r.Level))
		if err != nil {
			return err
		}
		// run_id identifies one immutable attempt. The Run lock serializes summing
		// and inserting its charges, including repeated reads of the same layer.
		var used int64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(bytes_read), 0) FROM bean_v2_knowledge_reads WHERE run_id=$1`, r.RunID).Scan(&used); err != nil {
			return err
		}
		if used > int64(manifest.BudgetBytes) {
			return domain.BadArtifact
		}
		if int64(layer.Bytes) > int64(manifest.BudgetBytes)-used {
			return domain.KnowledgeBudget
		}
		if _, err := tx.Exec(ctx, `INSERT INTO bean_v2_knowledge_reads (run_id, note_sha256, level, layer_sha256, bytes_read)
			VALUES ($1, $2, $3, $4, $5)`, r.RunID, r.Note.Digest, r.Level, layer.LayerHash, layer.Bytes); err != nil {
			return err
		}
		result = domain.WorkflowKnowledgeLayer{WorkflowKnowledgeRequest: r, LayerHash: layer.LayerHash, Bytes: layer.Bytes, Text: layer.Text}
		return nil
	})
	if err != nil {
		return domain.WorkflowKnowledgeLayer{}, err
	}
	return result, nil
}

func readSharedWorkflowLayer(ctx context.Context, tx pgx.Tx, r domain.WorkflowKnowledgeRequest, layerHash string) (domain.KnowledgeLayer, error) {
	var content string
	err := tx.QueryRow(ctx, `SELECT n.content FROM bean_v2_notes n JOIN bean_v2_shared_notes sh
		USING (project_id, alias, version, sha256)
		WHERE n.project_id=$1 AND n.alias=$2 AND n.version=$3 AND n.sha256=$4 FOR SHARE OF n,sh`,
		r.ProjectID, r.Note.Alias, r.Note.Version, r.Note.Digest).Scan(&content)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.KnowledgeLayer{}, domain.Missing
	}
	if err != nil {
		return domain.KnowledgeLayer{}, err
	}
	note := domain.ProjectMarkdown{ProjectMarkdownReceipt: r.Note, Content: []byte(content)}
	if note.Validate() != nil {
		return domain.KnowledgeLayer{}, domain.BadArtifact
	}
	layer, err := (domain.KnowledgeRead{Hash: r.Note.Digest, Text: content}).Layer(r.Level, domain.MaxKnowledgeBytes)
	if err != nil || layer.LayerHash != layerHash {
		return domain.KnowledgeLayer{}, domain.BadArtifact
	}
	return layer, nil
}
