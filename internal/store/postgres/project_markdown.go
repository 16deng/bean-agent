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
	saved, err := s.saveProjectMarkdown(ctx, actor, host, alias, req.ProjectMarkdownSave, []domain.WorkNoteSelection{req.Source})
	if err != nil {
		return domain.CuratedProjectMarkdown{}, err
	}
	return domain.CuratedProjectMarkdown{ProjectMarkdownReceipt: saved.ProjectMarkdownReceipt, Source: saved.Sources[0]}, nil
}

func (s *Store) CurateProjectMarkdownMany(ctx context.Context, actor string, host *project.Host, alias string, req domain.ProjectMarkdownMultiCuration) (domain.ProjectMarkdownLineage, error) {
	if len(req.Sources) == 0 {
		return domain.ProjectMarkdownLineage{}, domain.Invalid
	}
	return s.saveProjectMarkdown(ctx, actor, host, alias, req.ProjectMarkdownSave, req.Sources)
}

func (s *Store) saveProjectMarkdown(ctx context.Context, actor string, host *project.Host, alias string, req domain.ProjectMarkdownSave, sources []domain.WorkNoteSelection) (domain.ProjectMarkdownLineage, error) {
	var receipt domain.ProjectMarkdownLineage
	root, err := markdownRoot(actor, host)
	if err != nil {
		return receipt, err
	}
	if err = req.Validate(alias); err != nil {
		return receipt, err
	}
	if len(sources) > 0 {
		if err = domain.ValidateProjectMarkdownSources(sources); err != nil {
			return receipt, err
		}
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := lockProjectMarkdown(ctx, tx, root); err != nil {
			return err
		}
		if err := checkProjectMarkdownVersion(ctx, tx, alias, *req.Expected); err != nil {
			return err
		}
		for _, source := range sources {
			note, err := readWorkNote(ctx, tx, source)
			if err != nil {
				return err
			}
			receipt.Sources = append(receipt.Sources, note.WorkNoteRef)
		}
		saved, err := insertProjectMarkdown(ctx, tx, alias, req)
		if err != nil {
			return err
		}
		receipt.ProjectMarkdownReceipt = saved
		for i, source := range receipt.Sources {
			if _, err := tx.Exec(ctx, `INSERT INTO bean_project_markdown_sources(alias,version,source_order,note_id,note_digest)
				VALUES($1,$2,$3,$4,$5)`, receipt.Alias, receipt.Version, i+1, source.ID, source.Digest); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return domain.ProjectMarkdownLineage{}, err
	}
	return receipt, nil
}

func lockProjectMarkdown(ctx context.Context, tx pgx.Tx, root string) (string, error) {
	// Serialize version checks and inserts on the bound ledger row.
	var projectID string
	err := tx.QueryRow(ctx, `SELECT markdown_project_id::text FROM bean_thread WHERE id=$1 AND bound_root=$2 FOR UPDATE`, domain.Thread, root).Scan(&projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.Denied
	}
	return projectID, err
}

func checkProjectMarkdownVersion(ctx context.Context, tx pgx.Tx, alias string, expected int) error {
	var current int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(max(version),0) FROM bean_project_markdown WHERE alias=$1`, alias).Scan(&current); err != nil {
		return err
	}
	if current != expected {
		return domain.Stale
	}
	return nil
}

func insertProjectMarkdown(ctx context.Context, tx pgx.Tx, alias string, req domain.ProjectMarkdownSave) (domain.ProjectMarkdownReceipt, error) {
	var receipt domain.ProjectMarkdownReceipt
	err := tx.QueryRow(ctx, `INSERT INTO bean_project_markdown(alias,version,digest,content,author)
		VALUES($1,$2,$3,$4,'owner') RETURNING alias,version,digest`, alias, *req.Expected+1, req.Digest, req.Content).Scan(&receipt.Alias, &receipt.Version, &receipt.Digest)
	return receipt, err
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
	WHERE p.approved_by='owner'
	UNION ALL
	SELECT entry.alias,entry.version,entry.sha256 FROM bean_context_specs p
	CROSS JOIN LATERAL jsonb_to_recordset(p.knowledge_manifest->'entries') AS entry(alias text,version integer,sha256 text)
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
	lineage, err := s.ProjectMarkdownSources(ctx, actor, host, selected)
	if err != nil {
		return domain.CuratedProjectMarkdown{}, err
	}
	if len(lineage.Sources) != 1 {
		return domain.CuratedProjectMarkdown{}, domain.Missing
	}
	return domain.CuratedProjectMarkdown{ProjectMarkdownReceipt: selected, Source: lineage.Sources[0]}, nil
}

func (s *Store) ProjectMarkdownSources(ctx context.Context, actor string, host *project.Host, selected domain.ProjectMarkdownReceipt) (domain.ProjectMarkdownLineage, error) {
	var receipt domain.ProjectMarkdownLineage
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
		rows, err := tx.Query(ctx, `SELECT n.id,n.issue_id,n.run_id,n.attempt_id,n.digest,s.note_digest
			FROM bean_project_markdown m JOIN bean_project_markdown_sources s USING (alias,version)
			JOIN bean_work_notes n ON n.id=s.note_id
			WHERE m.alias=$1 AND m.version=$2 AND m.digest=$3 ORDER BY s.source_order`, selected.Alias, selected.Version, selected.Digest)
		if err != nil {
			return err
		}
		receipt.Sources, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.WorkNoteRef, error) {
			var source domain.WorkNoteRef
			var digest string
			if err := row.Scan(&source.ID, &source.Issue, &source.Run, &source.Attempt, &source.Digest, &digest); err != nil {
				return domain.WorkNoteRef{}, err
			}
			if source.Digest != digest {
				return domain.WorkNoteRef{}, errors.New("stored work note digest differs from the project Markdown source")
			}
			return source, nil
		})
		return err
	})
	if err != nil {
		return domain.ProjectMarkdownLineage{}, err
	}
	if len(receipt.Sources) == 0 {
		return domain.ProjectMarkdownLineage{}, domain.Missing
	}
	receipt.ProjectMarkdownReceipt = selected
	if receipt.Validate() != nil {
		return domain.ProjectMarkdownLineage{}, errors.New("invalid stored project Markdown sources")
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
		plan, err = insertDraft(ctx, tx, actor, draft, &selected, nil)
		return err
	})
	if err != nil {
		return domain.Plan{}, err
	}
	return plan, nil
}
