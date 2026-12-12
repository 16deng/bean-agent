package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// ListWorkflowEligibleRuns returns selectors for the admitted scope. The locks
// fence discovery against Device revocation and project state changes. A claim
// must still check the selected attempt against the current state.
func (s *Store) ListWorkflowEligibleRuns(ctx context.Context, ticket, projectID string, request domain.WorkflowEligibleRunsRequest,
	admit func(domain.WorkflowClaimScope) bool) ([]domain.WorkflowEligibleRun, error) {
	if admit == nil {
		return nil, domain.Denied
	}
	if !domain.ValidDigest(ticket) {
		return nil, domain.InvalidDeviceTicket
	}
	if !domain.ValidProjectID(projectID) || request.Validate() != nil {
		return nil, domain.Invalid
	}
	runs := []domain.WorkflowEligibleRun{}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		device, generation, err := lockWorkflowDevice(ctx, tx, ticket)
		if err != nil {
			return err
		}
		if !admit(domain.WorkflowClaimScope{ProjectID: projectID, Device: device, Generation: generation,
			Harness: request.Harness, Role: request.Role, Kind: request.Kind}) {
			return domain.Denied
		}
		if err := lockWorkflowProject(ctx, tx, projectID); err != nil {
			return err
		}
		plan, err := scanWorkflowPlan(tx.QueryRow(ctx, `SELECT project_id, revision, digest, spec_json, status, created_by, approved_by, approved_at, created_at
			FROM bean_v2_plans WHERE project_id=$1 AND status='approved' AND approved_by='owner'`, projectID))
		if errors.Is(err, domain.Missing) {
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, eligibleWorkflowRunsQuery, projectID, plan.Revision, plan.Digest,
			request.Kind, request.Role, device, request.Limit)
		if err != nil {
			return err
		}
		runs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[domain.WorkflowEligibleRun])
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Validate(projectID, request) != nil {
				return domain.BadArtifact
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return runs, nil
}

// Probe the (issue_id, attempt) index for each issue's latest attempt before
// filtering by kind or status. A newer ineligible Run must hide older ones.
// Branch on the requested kind ($4) so PostgreSQL can filter Issues before
// the probe. All eligibility checks precede the caller's final LIMIT.
const eligibleWorkflowRunsQuery = `SELECT i.project_id,i.plan_revision,p.digest,i.issue_id,i.issue_key,r.run_id,r.attempt,r.kind,
	COALESCE(d.delivery_id,''),COALESCE(d.delivery_digest,''),COALESCE(e.run_id,''),COALESCE(e.attempt,0)
	FROM bean_v2_issues i
	JOIN bean_v2_plans p ON p.project_id=i.project_id AND p.revision=i.plan_revision
	JOIN LATERAL jsonb_array_elements(p.spec_json->'issues') AS frozen(spec)
		ON frozen.spec->>'issue_key'=i.issue_key COLLATE "C"
	CROSS JOIN LATERAL (
		SELECT run_id,attempt,kind,status,worker_device,harness,native_session_id,tmux_target,last_heartbeat_at,
			target_delivery_id,target_delivery_sha256,upstream_deliveries_json,created_at
		FROM bean_v2_runs WHERE issue_id=i.issue_id ORDER BY attempt DESC LIMIT 1
	) r
	LEFT JOIN bean_v2_deliveries d ON r.kind='review' AND d.issue_id=i.issue_id AND d.delivery_id=i.current_delivery_id
		AND d.delivery_id=r.target_delivery_id AND d.delivery_digest=r.target_delivery_sha256
	LEFT JOIN bean_v2_runs e ON e.run_id=d.run_id AND e.issue_id=d.issue_id AND e.attempt=d.attempt
		AND e.kind='execute' AND e.status='completed' AND e.attempt=r.attempt-1
	WHERE i.project_id=$1 AND i.plan_revision=$2 AND p.digest=$3 AND p.status='approved' AND p.approved_by='owner'
		AND r.kind=$4 AND r.status='queued' AND r.worker_device IS NULL AND r.harness IS NULL
		AND r.native_session_id IS NULL AND r.tmux_target IS NULL AND r.last_heartbeat_at IS NULL
		AND i.issue_id COLLATE "C" ~ '^issue_[0-9a-f]{64}$' AND r.run_id COLLATE "C" ~ '^run_[0-9a-f]{64}$'
		AND i.role COLLATE "C"=frozen.spec->>'role' AND to_jsonb(i.depends_on)=frozen.spec->'depends_on'
		AND to_jsonb(i.write_paths)=frozen.spec->'write_paths'
		AND (($4='execute' AND i.status='ready' AND i.role COLLATE "C"=$5) OR
			($4='review' AND i.status='in_review' AND (p.spec_json->>'reviewer') COLLATE "C"=$5
			 AND d.delivery_id COLLATE "C" ~ '^[A-Za-z0-9_-]{1,96}$' AND e.run_id COLLATE "C" ~ '^run_[0-9a-f]{64}$'
			 AND e.worker_device COLLATE "C" ~ '^[A-Za-z0-9_-]{1,96}:[0-9a-f]{64}$' AND split_part(e.worker_device,':',1) COLLATE "C"<>$6
			 AND d.review_run_id IS NULL AND d.review_verdict IS NULL AND d.accepted_at IS NULL
			 AND NOT EXISTS (SELECT 1 FROM bean_v2_review_receipts reviewed WHERE reviewed.run_id=r.run_id)
			 AND r.upstream_deliveries_json=e.upstream_deliveries_json))
		AND jsonb_array_length(r.upstream_deliveries_json)=cardinality(i.depends_on)
		AND NOT EXISTS (
			SELECT 1 FROM jsonb_array_elements(r.upstream_deliveries_json) WITH ORDINALITY AS pin(item,position)
			LEFT JOIN bean_v2_issues upstream ON upstream.project_id=i.project_id AND upstream.plan_revision=i.plan_revision
				AND upstream.issue_key=pin.item->>'issue_key' AND upstream.status='accepted'
			LEFT JOIN bean_v2_deliveries signed ON signed.issue_id=upstream.issue_id AND signed.delivery_id=pin.item->>'delivery_id'
				AND signed.delivery_digest=pin.item->>'delivery_digest' AND signed.accepted_at IS NOT NULL
				AND (signed.accepted_by='owner' OR (p.spec_json->>'acceptor'='main' AND signed.accepted_by='main'))
			WHERE pin.item->>'issue_key' IS DISTINCT FROM i.depends_on[pin.position] OR signed.delivery_id IS NULL
				OR jsonb_typeof(pin.item->'delivery_id') IS DISTINCT FROM 'string' OR signed.delivery_id COLLATE "C" !~ '^[A-Za-z0-9_-]{1,96}$'
		)
	ORDER BY r.created_at,r.run_id COLLATE "C" LIMIT $7`
