package postgres

import (
	"context"
	"errors"
	"sort"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

const agentColumns = `a.agent_id, a.display_name, a.scope, COALESCE(a.project_id, ''),
	a.runtime_id, ` + runtimeEffectiveStatusSQL + `, a.model, COALESCE(a.reasoning_effort, ''),
	a.system_prompt, a.disable_native_orchestrator, a.allow_dispatch_subissues, a.read_only,
	a.session_policy, a.config_sha256, a.enabled, a.created_by, a.created_at, a.updated_at`

type agentQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func scanAgent(row pgx.Row) (domain.Agent, error) {
	var out domain.Agent
	out.Skills = []domain.AgentSkillSummary{}
	if err := row.Scan(&out.AgentID, &out.DisplayName, &out.Scope, &out.ProjectID,
		&out.RuntimeID, &out.RuntimeStatus, &out.Model, &out.ReasoningEffort,
		&out.SystemPrompt, &out.DisableNativeOrchestrator, &out.AllowDispatchSubissues,
		&out.ReadOnly, &out.SessionPolicy, &out.ConfigSHA256, &out.Enabled,
		&out.CreatedBy, &out.CreatedAt, &out.UpdatedAt); err != nil {
		return domain.Agent{}, err
	}
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	return out, nil
}

func loadAgentSkills(ctx context.Context, q agentQuerier, agentID string) ([]domain.AgentSkillSummary, error) {
	rows, err := q.Query(ctx, `SELECT a.position, s.skill_id, s.name, s.description, s.content_sha256, s.revision
		FROM bean_v2_agent_skills a
		JOIN bean_v2_skills s ON s.skill_id=a.skill_id
		WHERE a.agent_id=$1 ORDER BY a.position ASC`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.AgentSkillSummary{}
	for rows.Next() {
		var sum domain.AgentSkillSummary
		if err := rows.Scan(&sum.Position, &sum.SkillID, &sum.Name, &sum.Description, &sum.ContentSHA256, &sum.Revision); err != nil {
			return nil, err
		}
		out = append(out, sum)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func loadAgent(ctx context.Context, q agentQuerier, agentID string) (domain.Agent, error) {
	out, err := scanAgent(q.QueryRow(ctx, `SELECT `+agentColumns+`
		FROM bean_v2_agents a JOIN bean_v2_runtimes r ON r.runtime_id=a.runtime_id
		WHERE a.agent_id=$1`, agentID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Agent{}, domain.Missing
	}
	if err != nil {
		return domain.Agent{}, err
	}
	out.Skills, err = loadAgentSkills(ctx, q, agentID)
	if err != nil {
		return domain.Agent{}, err
	}
	if err := out.Validate(); err != nil {
		return domain.Agent{}, domain.BadArtifact
	}
	return out, nil
}

// PutAgent creates or replaces a named Agent. The lock order is
// bean_v2_runtimes -> bean_v2_skills(asc) -> bean_v2_agents -> bean_projects.
func (s *Store) PutAgent(ctx context.Context, actor, agentID string, write domain.AgentWrite) (domain.Agent, error) {
	if actor != "owner" {
		return domain.Agent{}, domain.Denied
	}
	if !domain.ValidAgentID(agentID) {
		return domain.Agent{}, domain.Invalid
	}
	spec, err := write.Normalize()
	if err != nil {
		return domain.Agent{}, err
	}
	var out domain.Agent
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var lockedRuntime string
		err := tx.QueryRow(ctx, `SELECT runtime_id FROM bean_v2_runtimes WHERE runtime_id=$1 FOR SHARE`,
			spec.RuntimeID).Scan(&lockedRuntime)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		skillHashes := make(map[string]string, len(spec.Skills))
		if len(spec.Skills) > 0 {
			sorted := append([]string(nil), spec.Skills...)
			sort.Strings(sorted)
			for _, skillID := range sorted {
				var digest string
				err := tx.QueryRow(ctx, `SELECT content_sha256 FROM bean_v2_skills WHERE skill_id=$1 FOR SHARE`,
					skillID).Scan(&digest)
				if errors.Is(err, pgx.ErrNoRows) {
					return domain.Missing
				}
				if err != nil {
					return err
				}
				skillHashes[skillID] = digest
			}
		}
		fingerprints := make([]domain.AgentSkillFingerprint, len(spec.Skills))
		for i, skillID := range spec.Skills {
			fingerprints[i] = domain.AgentSkillFingerprint{SkillID: skillID, ContentSHA256: skillHashes[skillID]}
		}
		configSHA := domain.AgentConfigSHA256(domain.AgentConfigInput{
			RuntimeID: spec.RuntimeID, Model: spec.Model, ReasoningEffort: spec.ReasoningEffort,
			SystemPrompt: spec.SystemPrompt, DisableNativeOrchestrator: spec.DisableNativeOrchestrator,
			AllowDispatchSubissues: spec.AllowDispatchSubissues, ReadOnly: spec.ReadOnly,
			SessionPolicy: spec.SessionPolicy, Skills: fingerprints,
		})
		_, err = tx.Exec(ctx, `INSERT INTO bean_v2_agents
			(agent_id, display_name, scope, project_id, runtime_id, model, reasoning_effort,
			 system_prompt, disable_native_orchestrator, allow_dispatch_subissues, read_only,
			 session_policy, config_sha256, enabled, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, 'owner')
			ON CONFLICT (agent_id) DO UPDATE SET
				display_name=EXCLUDED.display_name, scope=EXCLUDED.scope, project_id=EXCLUDED.project_id,
				runtime_id=EXCLUDED.runtime_id, model=EXCLUDED.model,
				reasoning_effort=EXCLUDED.reasoning_effort, system_prompt=EXCLUDED.system_prompt,
				disable_native_orchestrator=EXCLUDED.disable_native_orchestrator,
				allow_dispatch_subissues=EXCLUDED.allow_dispatch_subissues,
				read_only=EXCLUDED.read_only, session_policy=EXCLUDED.session_policy,
				config_sha256=EXCLUDED.config_sha256, enabled=EXCLUDED.enabled,
				updated_at=clock_timestamp()`,
			agentID, spec.DisplayName, spec.Scope, nullableString(spec.ProjectID), spec.RuntimeID,
			spec.Model, nullableString(spec.ReasoningEffort), spec.SystemPrompt,
			spec.DisableNativeOrchestrator, spec.AllowDispatchSubissues, spec.ReadOnly,
			spec.SessionPolicy, configSHA, spec.Enabled)
		if err != nil {
			return mapResourceDBError(err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM bean_v2_agent_skills WHERE agent_id=$1`, agentID); err != nil {
			return err
		}
		for position, skillID := range spec.Skills {
			if _, err := tx.Exec(ctx, `INSERT INTO bean_v2_agent_skills (agent_id, skill_id, position)
				VALUES ($1, $2, $3)`, agentID, skillID, position); err != nil {
				return mapResourceDBError(err)
			}
		}
		out, err = loadAgent(ctx, tx, agentID)
		return err
	})
	if err != nil {
		return domain.Agent{}, err
	}
	return out, nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// DeleteAgent removes an Agent only when no Issue or Run references it.
func (s *Store) DeleteAgent(ctx context.Context, actor, agentID string) error {
	if actor != "owner" {
		return domain.Denied
	}
	if !domain.ValidAgentID(agentID) {
		return domain.Invalid
	}
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var runtimeID string
		err := tx.QueryRow(ctx, `SELECT runtime_id FROM bean_v2_agents WHERE agent_id=$1`, agentID).Scan(&runtimeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		var lockedRuntime string
		err = tx.QueryRow(ctx, `SELECT runtime_id FROM bean_v2_runtimes WHERE runtime_id=$1 FOR SHARE`, runtimeID).Scan(&lockedRuntime)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		var currentRuntime string
		err = tx.QueryRow(ctx, `SELECT runtime_id FROM bean_v2_agents WHERE agent_id=$1 FOR UPDATE`, agentID).Scan(&currentRuntime)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if currentRuntime != runtimeID {
			return domain.Stale
		}
		var referenced bool
		if err := tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM bean_v2_issues WHERE assigned_agent_id=$1 OR reviewer_agent_id=$1)
			OR EXISTS (SELECT 1 FROM bean_v2_runs WHERE target_agent_id=$1)`, agentID).Scan(&referenced); err != nil {
			return err
		}
		if referenced {
			return domain.InUse
		}
		_, err = tx.Exec(ctx, `DELETE FROM bean_v2_agents WHERE agent_id=$1`, agentID)
		if isForeignKeyViolation(err) {
			return domain.InUse
		}
		return mapResourceDBError(err)
	})
}

// GetAgent returns one Agent with its runtime status projection and skills
// from one read snapshot.
func (s *Store) GetAgent(ctx context.Context, actor, agentID string) (domain.Agent, error) {
	if actor != "owner" && actor != "main" {
		return domain.Agent{}, domain.Denied
	}
	if !domain.ValidAgentID(agentID) {
		return domain.Agent{}, domain.Invalid
	}
	var out domain.Agent
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error {
			var err error
			out, err = loadAgent(ctx, tx, agentID)
			return err
		})
	if err != nil {
		return domain.Agent{}, err
	}
	return out, nil
}

// ListAgents returns all Agents ordered by agent_id from one read snapshot.
func (s *Store) ListAgents(ctx context.Context, actor string) ([]domain.Agent, error) {
	if actor != "owner" && actor != "main" {
		return nil, domain.Denied
	}
	out := []domain.Agent{}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT `+agentColumns+`
				FROM bean_v2_agents a JOIN bean_v2_runtimes r ON r.runtime_id=a.runtime_id
				ORDER BY a.agent_id ASC`)
			if err != nil {
				return err
			}
			index := map[string]int{}
			for rows.Next() {
				agent, err := scanAgent(rows)
				if err != nil {
					rows.Close()
					return err
				}
				index[agent.AgentID] = len(out)
				out = append(out, agent)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			skillRows, err := tx.Query(ctx, `SELECT a.agent_id, a.position, s.skill_id, s.name,
				s.description, s.content_sha256, s.revision
				FROM bean_v2_agent_skills a
				JOIN bean_v2_skills s ON s.skill_id=a.skill_id
				ORDER BY a.agent_id ASC, a.position ASC`)
			if err != nil {
				return err
			}
			defer skillRows.Close()
			for skillRows.Next() {
				var agentID string
				var sum domain.AgentSkillSummary
				if err := skillRows.Scan(&agentID, &sum.Position, &sum.SkillID, &sum.Name,
					&sum.Description, &sum.ContentSHA256, &sum.Revision); err != nil {
					return err
				}
				if idx, ok := index[agentID]; ok {
					out[idx].Skills = append(out[idx].Skills, sum)
				}
			}
			if err := skillRows.Err(); err != nil {
				return err
			}
			for i := range out {
				if err := out[i].Validate(); err != nil {
					return domain.BadArtifact
				}
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return out, nil
}
