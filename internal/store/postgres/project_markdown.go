package postgres

import (
	"context"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
)

func markdownRoot(actor string, host *project.Host) (string, error) {
	if actor != "owner" {
		return "", domain.Denied
	}
	return projectMarkdownRoot(host)
}

func projectMarkdownRoot(host *project.Host) (string, error) {
	if host == nil || host.Identity() == "" {
		return "", domain.Unavailable
	}
	return host.Identity(), nil
}

func checkProjectMarkdownBinding(ctx context.Context, q queryer, root string) error {
	var bound bool
	if err := q.QueryRow(ctx, "SELECT EXISTS(SELECT FROM bean_thread WHERE id=$1 AND bound_root=$2)", domain.Thread, root).Scan(&bound); err != nil {
		return err
	}
	if !bound {
		return domain.Denied
	}
	return nil
}

func (s *Store) SaveProjectMarkdown(ctx context.Context, actor string, host *project.Host, alias string, req domain.ProjectMarkdownSave) (domain.ProjectMarkdownReceipt, error) {
	receipt, err := s.saveProjectMarkdown(ctx, actor, host, alias, req, nil)
	return receipt.ProjectMarkdownReceipt, err
}

func (s *Store) CurateProjectMarkdown(ctx context.Context, actor string, host *project.Host, alias string, req domain.ProjectMarkdownCuration) (domain.CuratedProjectMarkdown, error) {
	return s.saveProjectMarkdown(ctx, actor, host, alias, req.ProjectMarkdownSave, &req.Source)
}

func (s *Store) saveProjectMarkdown(ctx context.Context, actor string, host *project.Host, alias string, req domain.ProjectMarkdownSave, source *domain.WorkNoteSelection) (domain.CuratedProjectMarkdown, error) {
	var receipt domain.CuratedProjectMarkdown
	root, err := markdownRoot(actor, host)
	if err != nil {
		return receipt, err
	}
	if err = req.Validate(alias); err != nil {
		return receipt, err
	}
	if source != nil {
		if err = source.Validate(); err != nil {
			return receipt, err
		}
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Use the existing singleton ledger row as the transaction lock. The
		// next statement sees the winning insert after waiting for that lock.
		var id string
		err := tx.QueryRow(ctx, `SELECT id FROM bean_thread WHERE id=$1 AND bound_root=$2 FOR UPDATE`, domain.Thread, root).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Denied
		}
		if err != nil {
			return err
		}
		var current int
		if err = tx.QueryRow(ctx, `SELECT COALESCE(max(version),0) FROM bean_project_markdown WHERE alias=$1`, alias).Scan(&current); err != nil {
			return err
		}
		if current != *req.Expected {
			return domain.Stale
		}
		if source != nil {
			note, err := readWorkNote(ctx, tx, *source)
			if err != nil {
				return err
			}
			receipt.Source = note.WorkNoteRef
		}
		if err := tx.QueryRow(ctx, `INSERT INTO bean_project_markdown(alias,version,digest,content,author)
			VALUES($1,$2,$3,$4,$5) RETURNING alias,version,digest`, alias, current+1, req.Digest, req.Content, actor).Scan(&receipt.Alias, &receipt.Version, &receipt.Digest); err != nil {
			return err
		}
		if source != nil {
			_, err := tx.Exec(ctx, `INSERT INTO bean_project_markdown_work_sources(alias,version,note_id,note_digest)
				VALUES($1,$2,$3,$4)`, receipt.Alias, receipt.Version, receipt.Source.ID, receipt.Source.Digest)
			return err
		}
		return nil
	})
	if err != nil {
		return domain.CuratedProjectMarkdown{}, err
	}
	return receipt, nil
}

func (s *Store) ReadProjectMarkdown(ctx context.Context, actor string, host *project.Host, selected domain.ProjectMarkdownReceipt) (domain.ProjectMarkdown, error) {
	root, err := markdownRoot(actor, host)
	if err != nil {
		return domain.ProjectMarkdown{}, err
	}
	return readProjectMarkdown(ctx, s.Pool, root, selected)
}

func readProjectMarkdown(ctx context.Context, q queryer, root string, selected domain.ProjectMarkdownReceipt) (domain.ProjectMarkdown, error) {
	var doc domain.ProjectMarkdown
	if err := selected.Validate(); err != nil {
		return doc, err
	}
	// A left join distinguishes a wrong binding from a missing selection in
	// one snapshot. The digest is part of the selection, not a lookup hint.
	var alias, digest, author *string
	var version *int
	err := q.QueryRow(ctx, `SELECT m.alias,m.version,m.digest,m.content,m.author
		FROM bean_thread t LEFT JOIN bean_project_markdown m
		ON m.alias=$3 AND m.version=$4 AND m.digest=$5
		WHERE t.id=$1 AND t.bound_root=$2`, domain.Thread, root, selected.Alias, selected.Version, selected.Digest).Scan(&alias, &version, &digest, &doc.Content, &author)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ProjectMarkdown{}, domain.Denied
	}
	if err != nil {
		return domain.ProjectMarkdown{}, err
	}
	if alias == nil {
		return domain.ProjectMarkdown{}, domain.Missing
	}
	if version == nil || digest == nil || author == nil || *author != "owner" {
		return domain.ProjectMarkdown{}, errors.New("invalid stored project Markdown metadata")
	}
	doc.ProjectMarkdownReceipt = domain.ProjectMarkdownReceipt{Alias: *alias, Version: *version, Digest: *digest}
	if doc.ProjectMarkdownReceipt != selected || doc.Validate() != nil {
		return domain.ProjectMarkdown{}, errors.New("invalid stored project Markdown")
	}
	return doc, nil
}

func (s *Store) ProjectMarkdownHistory(ctx context.Context, actor string, host *project.Host, alias string, before int) (domain.ProjectMarkdownHistory, error) {
	var page domain.ProjectMarkdownHistory
	root, err := markdownRoot(actor, host)
	if err != nil {
		return page, err
	}
	if !domain.ValidProjectMarkdownAlias(alias) || before < 0 || before > domain.MaxProjectMarkdownVersion {
		return page, domain.Invalid
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if err := checkProjectMarkdownBinding(ctx, tx, root); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT alias, version, digest FROM bean_project_markdown
			WHERE alias=$1 AND ($2::integer=0 OR version<$2) ORDER BY version DESC LIMIT $3`, alias, before, domain.ProjectMarkdownPageSize+1)
		if err != nil {
			return err
		}
		page.Versions, err = pgx.CollectRows(rows, pgx.RowToStructByPos[domain.ProjectMarkdownReceipt])
		return err
	})
	if err != nil {
		return domain.ProjectMarkdownHistory{}, err
	}
	if len(page.Versions) > domain.ProjectMarkdownPageSize {
		page.Versions = page.Versions[:domain.ProjectMarkdownPageSize]
		page.NextBefore = page.Versions[len(page.Versions)-1].Version
	}
	return page, nil
}

// An approved plan shares an exact source, even when it is no longer active.
// Saving the same bytes under a new alias or version does not share that source.
const approvedMarkdownSources = `SELECT s.alias,s.version,p.knowledge_digest AS digest
	FROM bean_plan_note_sources s JOIN bean_review_specs p USING (revision)
	WHERE p.approved_by='owner'`

func checkSharedProjectMarkdown(ctx context.Context, q queryer, selected domain.ProjectMarkdownReceipt) error {
	var shared bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT FROM (`+approvedMarkdownSources+`) shared
		WHERE alias=$1 AND version=$2 AND digest=$3)`, selected.Alias, selected.Version, selected.Digest).Scan(&shared); err != nil {
		return err
	}
	if !shared {
		return domain.Denied
	}
	return nil
}

func (s *Store) ProjectMarkdownProvenance(ctx context.Context, actor string, host *project.Host, selected domain.ProjectMarkdownReceipt) (domain.CuratedProjectMarkdown, error) {
	var receipt domain.CuratedProjectMarkdown
	if actor != "owner" && actor != "main" {
		return receipt, domain.Denied
	}
	root, err := projectMarkdownRoot(host)
	if err != nil {
		return receipt, err
	}
	if err = selected.Validate(); err != nil {
		return receipt, err
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if err := checkMainFence(ctx, tx); err != nil {
			return err
		}
		if err := checkProjectMarkdownBinding(ctx, tx, root); err != nil {
			return err
		}
		if actor == "main" {
			if err := checkSharedProjectMarkdown(ctx, tx, selected); err != nil {
				return err
			}
		}
		err := tx.QueryRow(ctx, `SELECT n.id,n.issue_id,n.run_id,n.attempt_id,n.digest
			FROM bean_project_markdown m JOIN bean_project_markdown_work_sources s USING (alias,version)
			JOIN bean_work_notes n ON n.id=s.note_id AND n.digest=s.note_digest
			WHERE m.alias=$1 AND m.version=$2 AND m.digest=$3`, selected.Alias, selected.Version, selected.Digest).
			Scan(&receipt.Source.ID, &receipt.Source.Issue, &receipt.Source.Run, &receipt.Source.Attempt, &receipt.Source.Digest)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		return err
	})
	if err != nil {
		return domain.CuratedProjectMarkdown{}, err
	}
	receipt.ProjectMarkdownReceipt = selected
	if receipt.Validate() != nil {
		return domain.CuratedProjectMarkdown{}, errors.New("invalid stored project Markdown source")
	}
	return receipt, nil
}

func (s *Store) SearchProjectMarkdown(ctx context.Context, actor string, host *project.Host, req domain.ProjectMarkdownSearch) (domain.ProjectMarkdownIndex, error) {
	var page domain.ProjectMarkdownIndex
	if actor != "owner" && actor != "main" {
		return page, domain.Denied
	}
	root, err := projectMarkdownRoot(host)
	if err != nil {
		return page, err
	}
	if err = req.Validate(); err != nil {
		return page, err
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		// Authorize the main credential against the same snapshot as the index.
		if err := checkMainFence(ctx, tx); err != nil {
			return err
		}
		if err := checkProjectMarkdownBinding(ctx, tx, root); err != nil {
			return err
		}
		// Pick the latest visible version before searching. Compare bytea
		// directly so old Markdown containing a NUL remains searchable.
		rows, err := tx.Query(ctx, `WITH visible AS MATERIALIZED (
			SELECT DISTINCT ON (m.alias COLLATE "C") m.alias,m.version,m.digest,m.content
			FROM bean_project_markdown m
			WHERE m.alias COLLATE "C" > $2::text
			AND ($1::text='owner' OR EXISTS(
				SELECT FROM (`+approvedMarkdownSources+`) shared
				WHERE shared.alias=m.alias AND shared.version=m.version AND shared.digest=m.digest
			))
			ORDER BY m.alias COLLATE "C", m.version DESC
		)
		SELECT alias,version,digest FROM visible
		WHERE $3::text='' OR strpos(alias,$3)>0 OR position(convert_to($3,'UTF8') in content)>0
		ORDER BY alias COLLATE "C" LIMIT $4`, actor, req.After, req.Query, domain.ProjectMarkdownPageSize+1)
		if err != nil {
			return err
		}
		page.Entries, err = pgx.CollectRows(rows, pgx.RowToStructByPos[domain.ProjectMarkdownReceipt])
		return err
	})
	if err != nil {
		return domain.ProjectMarkdownIndex{}, err
	}
	if len(page.Entries) > domain.ProjectMarkdownPageSize {
		page.Entries = page.Entries[:domain.ProjectMarkdownPageSize]
		page.NextAfter = page.Entries[len(page.Entries)-1].Alias
	}
	return page, nil
}

// A main may reselect an exact document already shared by an approved plan.
// Only the owner can introduce a private document or a new version.
func (s *Store) DraftProjectMarkdown(ctx context.Context, actor string, host *project.Host, selected domain.ProjectMarkdownReceipt, acceptor, reviewer string) (domain.Plan, error) {
	var plan domain.Plan
	if actor != "owner" && actor != "main" {
		return plan, domain.Denied
	}
	root, err := projectMarkdownRoot(host)
	if err != nil {
		return plan, err
	}
	spec := domain.CodingSpec(acceptor)
	spec.Reviewer = reviewer
	spec.KnowledgeHash = selected.Digest
	if selected.Validate() != nil || spec.Validate() != nil {
		return plan, domain.Invalid
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx); err != nil {
			return err
		}
		if actor == "main" {
			if err := checkSharedProjectMarkdown(ctx, tx, selected); err != nil {
				return err
			}
		}
		doc, err := readProjectMarkdown(ctx, tx, root, selected)
		if err != nil {
			return err
		}
		draft := domain.DraftInput{Spec: spec, KnowledgeBytes: doc.Content}
		if err := draft.Validate(); err != nil {
			return err
		}
		plan, err = insertDraft(ctx, tx, actor, draft, &selected)
		return err
	})
	if err != nil {
		return domain.Plan{}, err
	}
	return plan, nil
}
