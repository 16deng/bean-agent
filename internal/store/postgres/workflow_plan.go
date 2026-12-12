package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *Store) DraftWorkflowPlan(ctx context.Context, actor, projectID string, spec domain.WorkflowPlanSpec) (domain.WorkflowPlan, error) {
	if actor != "owner" && actor != "main" {
		return domain.WorkflowPlan{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) {
		return domain.WorkflowPlan{}, domain.Invalid
	}
	frozen, digest, err := spec.Freeze()
	if err != nil {
		return domain.WorkflowPlan{}, err
	}
	plan := domain.WorkflowPlan{ProjectID: projectID, Spec: frozen, Digest: digest, Status: "draft", CreatedBy: actor}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if actor == "main" {
			// Serialize a main write with credential handoff until the draft commits.
			if err := lockThread(ctx, tx); err != nil {
				return err
			}
		}
		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}
		var latest int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(max(revision), 0) FROM bean_v2_plans WHERE project_id=$1`, projectID).Scan(&latest); err != nil {
			return err
		}
		if latest == math.MaxInt32 {
			return domain.Unavailable
		}
		plan.Revision = latest + 1
		return tx.QueryRow(ctx, `INSERT INTO bean_v2_plans (project_id, revision, digest, spec_json, status, created_by)
			VALUES ($1, $2, $3, $4, 'draft', $5) RETURNING created_at`,
			projectID, plan.Revision, digest, frozen, actor).Scan(&plan.CreatedAt)
	})
	if err != nil {
		return domain.WorkflowPlan{}, err
	}
	return plan, nil
}

const workflowPlanQuery = `SELECT project_id, revision, digest, spec_json, status, created_by, approved_by, approved_at, created_at
	FROM bean_v2_plans WHERE project_id=$1 AND revision=$2`

func (s *Store) WorkflowPlan(ctx context.Context, actor, projectID string, revision int) (domain.WorkflowPlan, error) {
	if actor != "owner" && actor != "main" {
		return domain.WorkflowPlan{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || revision < 1 || revision > math.MaxInt32 {
		return domain.WorkflowPlan{}, domain.Invalid
	}
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	// Only an owner without a main credential has no fence to check before the read.
	// Send BEGIN and SELECT together, but commit only after validating the receipt.
	if actor == "owner" && ctx.Value(mainCredentialKey{}) == nil {
		var batch pgx.Batch
		batch.BeginTx(opts)
		batch.Queue(workflowPlanQuery, projectID, revision)
		results := s.Pool.SendBatch(ctx, &batch)
		tx := results.Tx()
		defer tx.Rollback(ctx)
		if _, err := results.Exec(); err != nil { // BEGIN
			_ = results.Close()
			return domain.WorkflowPlan{}, err
		}
		plan, readErr := scanWorkflowPlan(results.QueryRow())
		// A failed final sync takes precedence over a missing or invalid receipt.
		if err := results.Close(); err != nil {
			return domain.WorkflowPlan{}, err
		}
		if readErr != nil {
			return domain.WorkflowPlan{}, readErr
		}
		if err := tx.Commit(ctx); err != nil {
			return domain.WorkflowPlan{}, err
		}
		return plan, nil
	}
	var plan domain.WorkflowPlan
	err := pgx.BeginTxFunc(ctx, s.Pool, opts, func(tx pgx.Tx) error {
		if err := checkMainFence(ctx, tx); err != nil {
			return err
		}
		var err error
		plan, err = scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery, projectID, revision))
		return err
	})
	if err != nil {
		return domain.WorkflowPlan{}, err
	}
	return plan, nil
}

func (s *Store) ApproveWorkflowPlan(ctx context.Context, actor, projectID string, revision int, digest string) (domain.WorkflowPlan, error) {
	if actor != "owner" {
		return domain.WorkflowPlan{}, domain.Denied
	}
	if !domain.ValidProjectID(projectID) || revision < 1 || revision > math.MaxInt32 || !domain.ValidDigest(digest) {
		return domain.WorkflowPlan{}, domain.Invalid
	}
	var plan domain.WorkflowPlan
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}
		var err error
		plan, err = scanWorkflowPlan(tx.QueryRow(ctx, workflowPlanQuery+` FOR UPDATE`, projectID, revision))
		if err != nil {
			return err
		}
		if plan.Digest != digest {
			return domain.Stale
		}
		if plan.Status == "approved" {
			return nil
		}
		if plan.Status != "draft" || plan.ApprovedBy != nil {
			return domain.Stale
		}
		var newerApproved bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bean_v2_plans
			WHERE project_id=$1 AND status='approved' AND revision>$2)`, projectID, revision).Scan(&newerApproved); err != nil {
			return err
		}
		if newerApproved {
			return domain.Stale
		}
		if _, err := tx.Exec(ctx, `UPDATE bean_v2_plans SET status='superseded' WHERE project_id=$1 AND status='approved'`, projectID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `UPDATE bean_v2_plans SET status='approved', approved_by=$3, approved_at=statement_timestamp()
			WHERE project_id=$1 AND revision=$2 RETURNING status, approved_by, approved_at`,
			projectID, revision, actor).Scan(&plan.Status, &plan.ApprovedBy, &plan.ApprovedAt); err != nil {
			return err
		}
		return materializeWorkflowIssues(ctx, tx, plan)
	})
	if err != nil {
		return domain.WorkflowPlan{}, err
	}
	return plan, nil
}

func lockWorkflowProject(ctx context.Context, tx pgx.Tx, projectID string) error {
	// Draft revision allocation and approval share the same project row lock.
	var id string
	err := tx.QueryRow(ctx, `SELECT project_id FROM bean_projects WHERE project_id=$1 FOR UPDATE`, projectID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Missing
	}
	return err
}

func scanWorkflowPlan(row pgx.Row) (domain.WorkflowPlan, error) {
	var plan domain.WorkflowPlan
	var specJSON []byte
	err := row.Scan(&plan.ProjectID, &plan.Revision, &plan.Digest, &specJSON, &plan.Status,
		&plan.CreatedBy, &plan.ApprovedBy, &plan.ApprovedAt, &plan.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.WorkflowPlan{}, domain.Missing
	}
	if err != nil {
		return domain.WorkflowPlan{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(specJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&plan.Spec); err != nil {
		return domain.WorkflowPlan{}, domain.BadArtifact
	}
	frozen, digest, err := plan.Spec.Freeze()
	if err != nil || digest != plan.Digest {
		return domain.WorkflowPlan{}, domain.BadArtifact
	}
	plan.Spec = frozen
	return plan, nil
}

func materializeWorkflowIssues(ctx context.Context, tx pgx.Tx, plan domain.WorkflowPlan) error {
	for _, issue := range plan.Spec.Issues {
		status := "pending"
		if len(issue.DependsOn) == 0 {
			status = "ready"
		}
		// Project IDs and issue keys exclude the tuple separator.
		id := "issue_" + domain.Hash(fmt.Appendf(nil, "%s:%d:%s", plan.ProjectID, plan.Revision, issue.IssueKey))
		if _, err := tx.Exec(ctx, `INSERT INTO bean_v2_issues
			(issue_id, project_id, plan_revision, issue_key, parent_issue_key, title, role, depends_on, write_paths, checks_json, knowledge_manifest, status)
			VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7, $8, $9, $10, $11, $12)`,
			id, plan.ProjectID, plan.Revision, issue.IssueKey, issue.ParentIssueKey, issue.Title, issue.Role,
			issue.DependsOn, issue.WritePaths, issue.ChecksResolved, issue.KnowledgeManifest, status); err != nil {
			return err
		}
		if issue.KnowledgeManifest != nil {
			for _, entry := range issue.KnowledgeManifest.Entries {
				if err := shareWorkflowNote(ctx, tx, plan.ProjectID, entry); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func shareWorkflowNote(ctx context.Context, tx pgx.Tx, projectID string, entry domain.KnowledgeEntry) error {
	var digest, content string
	err := tx.QueryRow(ctx, `SELECT sha256, content FROM bean_v2_notes
		WHERE project_id=$1 AND alias=$2 AND version=$3 FOR SHARE`, projectID, entry.Alias, entry.Version).Scan(&digest, &content)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.BadArtifact
	}
	if err != nil {
		return err
	}
	if digest != entry.Digest || domain.Hash([]byte(content)) != entry.Digest {
		return domain.BadArtifact
	}
	note := domain.KnowledgeRead{Hash: digest, Text: content}
	title, err := note.Layer("title", domain.MaxKnowledgeBytes)
	if err != nil || title.LayerHash != entry.TitleHash {
		return domain.BadArtifact
	}
	summary, err := note.Layer("summary", domain.MaxKnowledgeBytes)
	if (err != nil && err != domain.Missing) || summary.LayerHash != entry.SummaryHash {
		return domain.BadArtifact
	}
	_, err = tx.Exec(ctx, `INSERT INTO bean_v2_shared_notes (project_id, alias, version, sha256) VALUES ($1, $2, $3, $4)
		ON CONFLICT (project_id, alias, version, sha256) DO NOTHING`, projectID, entry.Alias, entry.Version, entry.Digest)
	return err
}
