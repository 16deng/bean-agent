package postgres

import (
	"context"
	"embed"
	"errors"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed *.sql
var migrations embed.FS

type Store struct{ Pool *pgxpool.Pool }

func Open(ctx context.Context, dsn string) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("database configuration is missing")
	}
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	s := &Store{Pool: p}
	err = pgx.BeginFunc(ctx, p, func(tx pgx.Tx) error {
		return applyMigrations(ctx, tx, migrations)
	})
	if err != nil {
		p.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() { s.Pool.Close() }

type queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func readPlan(ctx context.Context, q queryer, rev int) (domain.Plan, error) {
	var p domain.Plan
	err := q.QueryRow(ctx, `SELECT r.revision,r.digest,r.title,r.acceptor,r.output_path,r.approved_by,r.approved_at,
  COALESCE(t.active=r.revision,false),r.source_path,r.operation,r.goal,r.suite_digest,r.knowledge_digest,r.knowledge_text,r.reviewer,r.follow,n.receipt,r.knowledge_manifest
  FROM bean_context_specs r LEFT JOIN bean_plan_note_receipts n USING (revision) CROSS JOIN bean_thread t WHERE r.revision=$1`, rev).Scan(
		&p.Revision, &p.Digest, &p.Spec.Title, &p.Spec.Acceptor, &p.Spec.Output, &p.ApprovedBy, &p.ApprovedAt, &p.Active,
		&p.Spec.Path, &p.Spec.Operation, &p.Spec.Goal, &p.Spec.Suite, &p.Spec.KnowledgeHash, &p.KnowledgeText,
		&p.Spec.Reviewer, &p.Spec.Follow, &p.KnowledgeSource, &p.KnowledgeManifest)
	if errors.Is(err, pgx.ErrNoRows) {
		err = domain.Missing
	}
	if err == nil {
		err = bindManifest(&p.Spec, p.KnowledgeManifest, p.Digest)
	}
	return p, err
}
func (s *Store) Plan(ctx context.Context, rev int) (domain.Plan, error) {
	return readPlan(ctx, s.Pool, rev)
}
func (s *Store) Draft(ctx context.Context, actor string, draft domain.DraftInput) (domain.Plan, error) {
	var p domain.Plan
	if err := draft.Validate(); err != nil {
		return p, err
	}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx); err != nil {
			return err
		}
		var e error
		p, e = insertDraft(ctx, tx, actor, draft, nil, nil)
		return e
	})
	return p, err
}

// insertDraft is called with a validated draft and the discussion lock held.
func insertDraft(ctx context.Context, tx pgx.Tx, actor string, draft domain.DraftInput, source *domain.ProjectMarkdownReceipt, manifest *domain.KnowledgeManifest) (domain.Plan, error) {
	var rev int
	if e := tx.QueryRow(ctx, "UPDATE bean_thread SET latest=latest+1 RETURNING latest").Scan(&rev); e != nil {
		return domain.Plan{}, e
	}
	spec := draft.Spec
	if _, e := tx.Exec(ctx, `INSERT INTO bean_context_specs(revision,title,acceptor,digest,output_path,source_path,operation,goal,
        suite_digest,knowledge_digest,knowledge_text,reviewer,follow,knowledge_manifest)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`, rev, spec.Title, spec.Acceptor, spec.Digest(),
		spec.Output, spec.Path, spec.Operation, spec.Goal, spec.Suite, spec.KnowledgeHash, string(draft.KnowledgeBytes), spec.Reviewer, spec.Follow, manifest); e != nil {
		return domain.Plan{}, e
	}
	if source != nil {
		if _, e := tx.Exec(ctx, "INSERT INTO bean_plan_note_sources(revision,alias,version) VALUES ($1,$2,$3)", rev, source.Alias, source.Version); e != nil {
			return domain.Plan{}, e
		}
	}
	if _, e := tx.Exec(ctx, "INSERT INTO bean_events(kind,revision,actor) VALUES('drafted',$1,$2)", rev, actor); e != nil {
		return domain.Plan{}, e
	}
	return readPlan(ctx, tx, rev)
}
func (s *Store) Approve(ctx context.Context, actor string, sel domain.Selection) (domain.Plan, error) {
	var p domain.Plan
	if actor != "owner" {
		return p, domain.Denied
	}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var latest int
		if e := tx.QueryRow(ctx, "SELECT latest FROM bean_thread FOR UPDATE").Scan(&latest); e != nil {
			return e
		}
		var e error
		p, e = readPlan(ctx, tx, sel.Revision)
		if e != nil {
			return e
		}
		if p.Digest != sel.Digest {
			return domain.Stale
		}
		if p.Active {
			return nil
		} // Reopening or repeating an approval preserves its first receipt.
		if p.Revision != latest || p.ApprovedBy != nil {
			return domain.Stale
		}
		if _, e = tx.Exec(ctx, "UPDATE bean_context_specs SET approved_by=$1,approved_at=now() WHERE revision=$2", actor, p.Revision); e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, "UPDATE bean_thread SET active=$1", p.Revision); e != nil {
			return e
		}
		var seq int64
		if e = tx.QueryRow(ctx, "INSERT INTO bean_events(kind,revision,actor) VALUES('approved',$1,$2) RETURNING thread_seq", p.Revision, actor).Scan(&seq); e != nil {
			return e
		}
		p, e = readPlan(ctx, tx, p.Revision)
		if e != nil {
			return e
		}
		return recordApprovalCheckpoint(ctx, tx, seq, p)
	})
	return p, err
}
func (s *Store) Comment(ctx context.Context, actor, body string) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO bean_events(kind,actor,detail) VALUES('comment',$1,$2)", actor, body)
		return err
	})
}

type Summary struct {
	Thread    string `json:"thread_id"`
	Runs      int    `json:"run_count"`
	Approvals int    `json:"approval_count"`
	Comments  int    `json:"comment_count"`
}

func (s *Store) Status(ctx context.Context) (Summary, error) {
	r := Summary{Thread: domain.Thread}
	e := s.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM bean_runs),count(*) FILTER (WHERE kind='approved'),count(*) FILTER (WHERE kind='comment') FROM bean_events`).Scan(&r.Runs, &r.Approvals, &r.Comments)
	return r, e
}
func Revision(v string) (int, error) {
	n, e := strconv.Atoi(v)
	if e != nil || n < 1 || n > 2147483647 {
		return 0, domain.Invalid
	}
	return n, nil
}
