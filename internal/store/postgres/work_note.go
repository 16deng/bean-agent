package postgres

import (
	"bytes"
	"context"
	"errors"
	"strconv"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
)

// Hold the same lock as approval, worker transitions and main handoff.
func lockWorkNoteProject(ctx context.Context, tx pgx.Tx, host *project.Host) error {
	if host == nil || host.Identity() == "" {
		return domain.Unavailable
	}
	if err := lockThread(ctx, tx); err != nil {
		return err
	}
	var bound bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bean_thread WHERE id=$1 AND bound_root=$2)`, domain.Thread, host.Identity()).Scan(&bound); err != nil {
		return err
	}
	if !bound {
		return domain.Denied
	}
	return nil
}

func (s *Store) AppendWorkNote(ctx context.Context, actor string, host *project.Host, run int, attempt, key string, in domain.WorkNoteInput) (domain.WorkNoteRef, error) {
	var note domain.WorkNoteRef
	if actor != "worker" {
		return note, domain.Denied
	}
	if run < 1 || !domain.ValidRequestKey(attempt) || !domain.ValidRequestKey(key) || in.Validate() != nil {
		return note, domain.Invalid
	}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockWorkNoteProject(ctx, tx, host); err != nil {
			return err
		}
		v, err := lookup(ctx, tx, run)
		if err != nil {
			return err
		}
		if v.Attempt != attempt {
			return domain.WrongAttempt
		}
		if !v.active {
			return domain.Unapproved
		}
		if v.RunState != "running" {
			return domain.WrongState
		}
		if v.InputHash != in.InputDigest {
			return domain.BadArtifact
		}
		note = domain.WorkNoteRef{Issue: v.Issue, Run: run, Attempt: attempt, Digest: in.Digest}
		var previous domain.WorkNote
		err = tx.QueryRow(ctx, `SELECT id,issue_id,digest,markdown FROM bean_work_notes WHERE run_id=$1 AND attempt_id=$2 AND request_key=$3`, run, attempt, key).
			Scan(&previous.ID, &previous.Issue, &previous.Digest, &previous.Markdown)
		if err == nil {
			if previous.Issue != note.Issue || previous.Digest != note.Digest || !bytes.Equal(previous.Markdown, in.Markdown) {
				return domain.KeyConflict
			}
			note.ID = previous.ID
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO bean_work_notes(issue_id,run_id,attempt_id,request_key,digest,markdown)
			VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`, note.Issue, run, attempt, key, note.Digest, in.Markdown).Scan(&note.ID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO bean_events(revision,run_id,kind,actor,detail)
			VALUES ($1,$2,'work.note_added',$3,$4)`, v.Revision, run, actor, strconv.FormatInt(note.ID, 10))
		return err
	})
	if err != nil {
		return domain.WorkNoteRef{}, err
	}
	return note, nil
}

func (s *Store) ListWorkNotes(ctx context.Context, actor string, host *project.Host, issue int, after int64) (domain.WorkNotePage, error) {
	if actor != "owner" && actor != "main" {
		return domain.WorkNotePage{}, domain.Denied
	}
	if issue < 1 || after < 0 {
		return domain.WorkNotePage{}, domain.Invalid
	}
	page := domain.WorkNotePage{Issue: issue, NextAfter: after, Notes: []domain.WorkNoteRef{}}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockWorkNoteProject(ctx, tx, host); err != nil {
			return err
		}
		var found bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM bean_issues WHERE id=$1)`, issue).Scan(&found); err != nil {
			return err
		}
		if !found {
			return domain.Missing
		}
		rows, err := tx.Query(ctx, `SELECT id,issue_id,run_id,attempt_id,digest FROM bean_work_notes
			WHERE issue_id=$1 AND id>$2 ORDER BY id LIMIT $3`, issue, after, domain.WorkNotePageSize+1)
		if err != nil {
			return err
		}
		notes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.WorkNoteRef])
		if err != nil {
			return err
		}
		page.More = len(notes) > domain.WorkNotePageSize
		page.Notes = append(page.Notes, notes[:min(len(notes), domain.WorkNotePageSize)]...)
		if len(page.Notes) > 0 {
			page.NextAfter = page.Notes[len(page.Notes)-1].ID
		}
		return nil
	})
	if err != nil {
		return domain.WorkNotePage{}, err
	}
	return page, nil
}

func (s *Store) ReadWorkNote(ctx context.Context, actor string, host *project.Host, issue int, id int64, digest string) (domain.WorkNote, error) {
	if actor != "owner" && actor != "main" {
		return domain.WorkNote{}, domain.Denied
	}
	selected := domain.WorkNoteSelection{ID: id, Issue: issue, Digest: digest}
	if err := selected.Validate(); err != nil {
		return domain.WorkNote{}, err
	}
	var note domain.WorkNote
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockWorkNoteProject(ctx, tx, host); err != nil {
			return err
		}
		var err error
		note, err = readWorkNote(ctx, tx, selected)
		return err
	})
	if err != nil {
		return domain.WorkNote{}, err
	}
	return note, nil
}

func readWorkNote(ctx context.Context, q queryer, selected domain.WorkNoteSelection) (domain.WorkNote, error) {
	var note domain.WorkNote
	err := q.QueryRow(ctx, `SELECT id,issue_id,run_id,attempt_id,digest,markdown FROM bean_work_notes
		WHERE id=$1 AND issue_id=$2 AND digest=$3`, selected.ID, selected.Issue, selected.Digest).
		Scan(&note.ID, &note.Issue, &note.Run, &note.Attempt, &note.Digest, &note.Markdown)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.WorkNote{}, domain.Missing
	}
	if err != nil {
		return domain.WorkNote{}, err
	}
	if note.Validate() != nil {
		return domain.WorkNote{}, errors.New("invalid stored work note")
	}
	return note, nil
}
