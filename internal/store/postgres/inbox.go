package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

const inboxColumns = `id, project_id, issue_id, kind, dedupe_key, title, summary, status,
	snoozed_until, created_at, updated_at, resolved_at, resolved_note`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanInboxItem(row rowScanner) (domain.InboxItem, error) {
	var item domain.InboxItem
	if err := row.Scan(&item.ID, &item.ProjectID, &item.IssueID, &item.Kind, &item.DedupeKey,
		&item.Title, &item.Summary, &item.Status, &item.SnoozedUntil, &item.CreatedAt,
		&item.UpdatedAt, &item.ResolvedAt, &item.ResolutionNote); err != nil {
		return domain.InboxItem{}, err
	}
	item.CreatedAt = item.CreatedAt.UTC()
	item.UpdatedAt = item.UpdatedAt.UTC()
	if item.SnoozedUntil != nil {
		t := item.SnoozedUntil.UTC()
		item.SnoozedUntil = &t
	}
	if item.ResolvedAt != nil {
		t := item.ResolvedAt.UTC()
		item.ResolvedAt = &t
	}
	if err := item.Validate(item.ProjectID); err != nil {
		return domain.InboxItem{}, domain.BadArtifact
	}
	return item, nil
}

func inboxActor(actor string) error {
	if actor != "owner" && actor != "main" {
		return domain.Denied
	}
	return nil
}

func normalizedInboxNow(now time.Time) time.Time {
	if now.IsZero() {
		return time.Now().UTC()
	}
	return now.UTC()
}

func createInboxItemTx(ctx context.Context, tx pgx.Tx, projectID string, req domain.InboxCreateRequest, now time.Time) (domain.InboxItem, bool, error) {
	if err := req.Validate(); err != nil {
		return domain.InboxItem{}, false, err
	}
	var exists int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM bean_v2_issues WHERE project_id=$1 AND issue_id=$2`,
		projectID, req.IssueID).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.InboxItem{}, false, domain.Missing
		}
		return domain.InboxItem{}, false, err
	}
	item, err := scanInboxItem(tx.QueryRow(ctx, `INSERT INTO inbox_items
		(project_id, issue_id, kind, dedupe_key, title, summary, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$7)
		ON CONFLICT (dedupe_key) WHERE status IN ('open', 'snoozed') DO NOTHING
		RETURNING `+inboxColumns, projectID, req.IssueID, req.Kind, req.DedupeKey,
		req.Title, req.Summary, now))
	if err == nil {
		return item, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.InboxItem{}, false, err
	}
	// Active dedupe: wake an expired snooze so callers always see an open item.
	item, err = scanInboxItem(tx.QueryRow(ctx, `UPDATE inbox_items
		SET status='open', snoozed_until=NULL, updated_at=$2
		WHERE dedupe_key=$1 AND status='snoozed' AND snoozed_until <= $2
		RETURNING `+inboxColumns, req.DedupeKey, now))
	if err == nil {
		return item, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.InboxItem{}, false, err
	}
	item, err = scanInboxItem(tx.QueryRow(ctx, `SELECT `+inboxColumns+` FROM inbox_items
		WHERE dedupe_key=$1 AND status IN ('open', 'snoozed')`, req.DedupeKey))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.InboxItem{}, false, domain.BadArtifact
		}
		return domain.InboxItem{}, false, err
	}
	return item, false, nil
}

// CreateInboxItem inserts one deduplicated decision item; an existing active
// item with the same dedupe_key is returned with created=false.
func (s *Store) CreateInboxItem(ctx context.Context, actor, projectID string, req domain.InboxCreateRequest, now time.Time) (domain.InboxItem, bool, error) {
	if err := inboxActor(actor); err != nil {
		return domain.InboxItem{}, false, err
	}
	if !domain.ValidProjectID(projectID) {
		return domain.InboxItem{}, false, domain.Invalid
	}
	now = normalizedInboxNow(now)
	var item domain.InboxItem
	var created bool
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		item, created, err = createInboxItemTx(ctx, tx, projectID, req, now)
		return err
	})
	if err != nil {
		return domain.InboxItem{}, false, err
	}
	return item, created, nil
}

// ListInboxItems returns active items (open first, then snoozed) after
// expiring snoozes whose deadline has passed.
func (s *Store) ListInboxItems(ctx context.Context, actor, projectID string, now time.Time, limit int) ([]domain.InboxItem, error) {
	if err := inboxActor(actor); err != nil {
		return nil, err
	}
	if !domain.ValidProjectID(projectID) {
		return nil, domain.Invalid
	}
	if limit <= 0 || limit > domain.MaxInboxListItems {
		limit = domain.MaxInboxListItems
	}
	now = normalizedInboxNow(now)
	items := make([]domain.InboxItem, 0)
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var exists int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM bean_projects WHERE project_id=$1`, projectID).Scan(&exists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.Missing
			}
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE inbox_items SET status='open', snoozed_until=NULL, updated_at=$2
			WHERE project_id=$1 AND status='snoozed' AND snoozed_until <= $2`, projectID, now); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+inboxColumns+` FROM inbox_items
			WHERE project_id=$1 AND status IN ('open', 'snoozed')
			ORDER BY CASE status WHEN 'open' THEN 0 ELSE 1 END, created_at DESC, id DESC
			LIMIT $2`, projectID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanInboxItem(rows)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

// SnoozeInboxItem silences one active item until the bounded deadline.
func (s *Store) SnoozeInboxItem(ctx context.Context, actor, projectID string, id int64, req domain.InboxSnoozeRequest, now time.Time) (domain.InboxItem, error) {
	if err := inboxActor(actor); err != nil {
		return domain.InboxItem{}, err
	}
	if !domain.ValidProjectID(projectID) || id < 1 {
		return domain.InboxItem{}, domain.Invalid
	}
	now = normalizedInboxNow(now)
	if err := req.Validate(now); err != nil {
		return domain.InboxItem{}, err
	}
	var item domain.InboxItem
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		item, err = scanInboxItem(tx.QueryRow(ctx, `UPDATE inbox_items
			SET status='snoozed', snoozed_until=$3, updated_at=$4
			WHERE project_id=$1 AND id=$2 AND status IN ('open', 'snoozed')
			RETURNING `+inboxColumns, projectID, id, req.Until.UTC(), now))
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var status string
		err = tx.QueryRow(ctx, `SELECT status FROM inbox_items WHERE project_id=$1 AND id=$2`, projectID, id).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if status == domain.InboxStatusResolved {
			return domain.WrongState
		}
		return domain.Missing
	})
	if err != nil {
		return domain.InboxItem{}, err
	}
	return item, nil
}

// ResolveInboxItem closes one active item with an optional bounded note.
func (s *Store) ResolveInboxItem(ctx context.Context, actor, projectID string, id int64, req domain.InboxResolveRequest, now time.Time) (domain.InboxItem, error) {
	if err := inboxActor(actor); err != nil {
		return domain.InboxItem{}, err
	}
	if !domain.ValidProjectID(projectID) || id < 1 || req.Validate() != nil {
		return domain.InboxItem{}, domain.Invalid
	}
	now = normalizedInboxNow(now)
	var item domain.InboxItem
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		item, err = scanInboxItem(tx.QueryRow(ctx, `UPDATE inbox_items
			SET status='resolved', snoozed_until=NULL, resolved_at=$3, resolved_note=$4, updated_at=$3
			WHERE project_id=$1 AND id=$2 AND status IN ('open', 'snoozed')
			RETURNING `+inboxColumns, projectID, id, now, req.Note))
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var status string
		err = tx.QueryRow(ctx, `SELECT status FROM inbox_items WHERE project_id=$1 AND id=$2`, projectID, id).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		if err != nil {
			return err
		}
		if status == domain.InboxStatusResolved {
			return domain.WrongState
		}
		return domain.Missing
	})
	if err != nil {
		return domain.InboxItem{}, err
	}
	return item, nil
}

func wakeInboxItemsForIssueTx(ctx context.Context, tx pgx.Tx, projectID, issueID string, now time.Time) ([]domain.InboxItem, error) {
	rows, err := tx.Query(ctx, `UPDATE inbox_items
		SET status='open', snoozed_until=NULL, updated_at=$3
		WHERE project_id=$1 AND issue_id=$2 AND status='snoozed'
		RETURNING `+inboxColumns, projectID, issueID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	woken := make([]domain.InboxItem, 0)
	for rows.Next() {
		item, err := scanInboxItem(rows)
		if err != nil {
			return nil, err
		}
		woken = append(woken, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return woken, nil
}

// WakeInboxForIssue reopens snoozed items for one issue after a qualifying
// event (failure, mention, reassignment or upstream completion).
func (s *Store) WakeInboxForIssue(ctx context.Context, actor, projectID string, req domain.InboxWakeRequest, now time.Time) ([]domain.InboxItem, error) {
	if err := inboxActor(actor); err != nil {
		return nil, err
	}
	if !domain.ValidProjectID(projectID) || req.Validate() != nil {
		return nil, domain.Invalid
	}
	now = normalizedInboxNow(now)
	var woken []domain.InboxItem
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var exists int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM bean_v2_issues WHERE project_id=$1 AND issue_id=$2`,
			projectID, req.IssueID).Scan(&exists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.Missing
			}
			return err
		}
		var err error
		woken, err = wakeInboxItemsForIssueTx(ctx, tx, projectID, req.IssueID, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return woken, nil
}

func wakeDependentInboxItemsTx(ctx context.Context, tx pgx.Tx, projectID string, planRevision int, completedIssueKey string, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE inbox_items
		SET status='open', snoozed_until=NULL, updated_at=$3
		WHERE project_id=$1 AND status='snoozed' AND issue_id IN (
			SELECT issue_id FROM bean_v2_issues
			WHERE project_id=$1 AND plan_revision=$2 AND $4 = ANY(depends_on)
		)`, projectID, planRevision, now, completedIssueKey)
	return err
}
