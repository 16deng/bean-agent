package postgres

import (
	"context"
	"errors"
	"strings"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (s *Store) RegisterProject(ctx context.Context, actor string, reg domain.ProjectRegistration) (domain.Project, error) {
	var p domain.Project
	if actor != "owner" {
		return p, domain.Denied
	}
	reg.Name = strings.TrimSpace(reg.Name)
	if err := reg.Validate(); err != nil {
		return p, err
	}
	id := reg.ProjectID
	if id == "" {
		id = domain.NewProjectID()
	}
	err := s.Pool.QueryRow(ctx, `INSERT INTO bean_projects (project_id, name, git_remote, initial_commit, created_by)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (project_id) DO NOTHING
		RETURNING project_id, name, git_remote, initial_commit, created_by, created_at`,
		id, reg.Name, reg.GitRemote, reg.InitialCommit, actor).Scan(
		&p.ID, &p.Name, &p.GitRemote, &p.InitialCommit, &p.CreatedBy, &p.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		if reg.ProjectID == "" {
			return p, domain.Unavailable
		}
		// An insert without a returned row has already waited for any
		// concurrent insert of this identity to finish.
		p, err = s.Project(ctx, id)
		if err == nil && (p.Name != reg.Name || p.GitRemote != reg.GitRemote || p.InitialCommit != reg.InitialCommit) {
			return domain.Project{}, domain.KeyConflict
		}
	}
	return p, err
}

func (s *Store) Project(ctx context.Context, id string) (domain.Project, error) {
	var p domain.Project
	if !domain.ValidProjectID(id) {
		return p, domain.Invalid
	}
	err := s.Pool.QueryRow(ctx, `SELECT project_id, name, git_remote, initial_commit, created_by, created_at
		FROM bean_projects WHERE project_id=$1`, id).Scan(
		&p.ID, &p.Name, &p.GitRemote, &p.InitialCommit, &p.CreatedBy, &p.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, domain.Missing
	}
	// Older controls accepted private transport metadata. Return only the
	// public form, even before the owner cleans an existing database.
	p.GitRemote, _ = domain.ProjectRemote(p.GitRemote)
	return p, err
}

func (s *Store) ListProjects(ctx context.Context) ([]domain.Project, error) {
	rows, err := s.Pool.Query(ctx, `SELECT project_id, name, git_remote, initial_commit, created_by, created_at
		FROM bean_projects ORDER BY created_at ASC, project_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Project{}
	for rows.Next() {
		var p domain.Project
		if err := rows.Scan(&p.ID, &p.Name, &p.GitRemote, &p.InitialCommit, &p.CreatedBy, &p.CreatedAt); err != nil {
			return nil, err
		}
		p.GitRemote, _ = domain.ProjectRemote(p.GitRemote)
		out = append(out, p)
	}
	return out, rows.Err()
}
