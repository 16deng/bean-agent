package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

const skillColumns = `skill_id, name, description, skill_md, files_json,
	content_sha256, revision, created_by, created_at, updated_at`

func scanSkill(row pgx.Row) (domain.Skill, error) {
	var out domain.Skill
	var filesRaw []byte
	if err := row.Scan(&out.SkillID, &out.Name, &out.Description, &out.SkillMD, &filesRaw,
		&out.ContentSHA256, &out.Revision, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt); err != nil {
		return domain.Skill{}, err
	}
	files := map[string]string{}
	if err := json.Unmarshal(filesRaw, &files); err != nil || files == nil {
		return domain.Skill{}, domain.BadArtifact
	}
	out.FilesJSON = files
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	if err := out.Validate(); err != nil {
		return domain.Skill{}, domain.BadArtifact
	}
	return out, nil
}

// PutSkill creates or replaces a Skill, then refreshes config_sha256 for every
// bound Agent in ascending agent_id order while holding the Skill row lock.
func (s *Store) PutSkill(ctx context.Context, actor, skillID string, write domain.SkillWrite) (domain.Skill, error) {
	if actor != "owner" {
		return domain.Skill{}, domain.Denied
	}
	if !domain.ValidSkillID(skillID) {
		return domain.Skill{}, domain.Invalid
	}
	normalized, digest, err := write.Normalize()
	if err != nil {
		return domain.Skill{}, err
	}
	filesRaw, err := json.Marshal(normalized.FilesJSON)
	if err != nil {
		return domain.Skill{}, domain.Invalid
	}
	var out domain.Skill
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `INSERT INTO bean_v2_skills
			(skill_id, name, description, skill_md, files_json, content_sha256, created_by)
			VALUES ($1, $2, $3, $4, $5::jsonb, $6, 'owner')
			ON CONFLICT (skill_id) DO UPDATE
			SET name=EXCLUDED.name, description=EXCLUDED.description, skill_md=EXCLUDED.skill_md,
				files_json=EXCLUDED.files_json, content_sha256=EXCLUDED.content_sha256,
				revision=bean_v2_skills.revision+1, updated_at=clock_timestamp()
			RETURNING `+skillColumns,
			skillID, normalized.Name, normalized.Description, normalized.SkillMD, string(filesRaw), digest)
		saved, scanErr := scanSkill(row)
		if scanErr != nil {
			return mapResourceDBError(scanErr)
		}
		out = saved

		// Acquire bound Agent locks in ascending agent_id order to preserve the
		// global lock order: bean_v2_skills -> bean_v2_agents(asc).
		agentIDs, err := boundAgentIDs(ctx, tx, skillID)
		if err != nil {
			return err
		}
		for _, agentID := range agentIDs {
			var locked string
			if err := tx.QueryRow(ctx, `SELECT agent_id FROM bean_v2_agents WHERE agent_id=$1 FOR UPDATE`, agentID).Scan(&locked); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					continue
				}
				return err
			}
			if err := refreshAgentConfigTx(ctx, tx, agentID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return domain.Skill{}, err
	}
	return out, nil
}

func boundAgentIDs(ctx context.Context, tx pgx.Tx, skillID string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT agent_id FROM bean_v2_agent_skills WHERE skill_id=$1 ORDER BY agent_id ASC`, skillID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func refreshAgentConfigTx(ctx context.Context, tx pgx.Tx, agentID string) error {
	var runtimeID, model, reasoningEffort, systemPrompt, sessionPolicy string
	var disableNative, allowDispatch, readOnly bool
	if err := tx.QueryRow(ctx, `SELECT runtime_id, model, COALESCE(reasoning_effort, ''), system_prompt,
		disable_native_orchestrator, allow_dispatch_subissues, read_only, session_policy
		FROM bean_v2_agents WHERE agent_id=$1`, agentID).Scan(
		&runtimeID, &model, &reasoningEffort, &systemPrompt, &disableNative, &allowDispatch, &readOnly, &sessionPolicy); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		return err
	}
	rows, err := tx.Query(ctx, `SELECT s.skill_id, s.content_sha256
		FROM bean_v2_agent_skills a
		JOIN bean_v2_skills s ON s.skill_id=a.skill_id
		WHERE a.agent_id=$1 ORDER BY a.position ASC, s.skill_id ASC`, agentID)
	if err != nil {
		return err
	}
	skills := []domain.AgentSkillFingerprint{}
	for rows.Next() {
		var bound domain.AgentSkillFingerprint
		if err := rows.Scan(&bound.SkillID, &bound.ContentSHA256); err != nil {
			rows.Close()
			return err
		}
		skills = append(skills, bound)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	digest := domain.AgentConfigSHA256(domain.AgentConfigInput{
		RuntimeID: runtimeID, Model: model, ReasoningEffort: reasoningEffort,
		SystemPrompt: systemPrompt, DisableNativeOrchestrator: disableNative,
		AllowDispatchSubissues: allowDispatch, ReadOnly: readOnly, SessionPolicy: sessionPolicy,
		Skills: skills,
	})
	_, err = tx.Exec(ctx, `UPDATE bean_v2_agents SET config_sha256=$2, updated_at=clock_timestamp()
		WHERE agent_id=$1 AND config_sha256 <> $2`, agentID, digest)
	return err
}

// DeleteSkill removes an unreferenced Skill; bound Skills return domain.InUse.
func (s *Store) DeleteSkill(ctx context.Context, actor, skillID string) error {
	if actor != "owner" {
		return domain.Denied
	}
	if !domain.ValidSkillID(skillID) {
		return domain.Invalid
	}
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `SELECT skill_id FROM bean_v2_skills WHERE skill_id=$1 FOR UPDATE`, skillID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		var bound bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bean_v2_agent_skills WHERE skill_id=$1)`, skillID).Scan(&bound); err != nil {
			return err
		}
		if bound {
			return domain.InUse
		}
		_, err = tx.Exec(ctx, `DELETE FROM bean_v2_skills WHERE skill_id=$1`, skillID)
		if isForeignKeyViolation(err) {
			return domain.InUse
		}
		return mapResourceDBError(err)
	})
}

// GetSkill returns one Skill to owner or main readers.
func (s *Store) GetSkill(ctx context.Context, actor, skillID string) (domain.Skill, error) {
	if actor != "owner" && actor != "main" {
		return domain.Skill{}, domain.Denied
	}
	if !domain.ValidSkillID(skillID) {
		return domain.Skill{}, domain.Invalid
	}
	out, err := scanSkill(s.Pool.QueryRow(ctx, `SELECT `+skillColumns+` FROM bean_v2_skills WHERE skill_id=$1`, skillID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Skill{}, domain.Missing
	}
	if err != nil {
		return domain.Skill{}, err
	}
	return out, nil
}

// ListSkills returns all Skills ordered by skill_id.
func (s *Store) ListSkills(ctx context.Context, actor string) ([]domain.Skill, error) {
	if actor != "owner" && actor != "main" {
		return nil, domain.Denied
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+skillColumns+` FROM bean_v2_skills ORDER BY skill_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Skill{}
	for rows.Next() {
		skill, err := scanSkill(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, skill)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
