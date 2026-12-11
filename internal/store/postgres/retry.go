package postgres

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode"

	"github.com/16deng/bean-agent/internal/coding"
	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/project"
	"github.com/jackc/pgx/v5"
)

const checkColumns = "run_id,previous_attempt,next_attempt,input_digest,evidence,checked_by,checked_at"

func readCheck(row pgx.Row) (c domain.RetryCheck, err error) {
	err = row.Scan(checkFields(&c)...)
	return
}

func checkFields(c *domain.RetryCheck) []any {
	return []any{&c.Run, &c.Previous, &c.Next, &c.Hash, &c.Evidence, &c.By, &c.At}
}

func retryFiles(host *project.Host, v record) error {
	if host == nil {
		return domain.Pending
	}
	src, e := host.Read(v.Spec.Path)
	if e != nil || !bytes.Equal(src, v.Input) || domain.Hash(src) != v.InputHash {
		return domain.Changed
	}
	for _, p := range []string{domain.CodingFile(v.Run), fmt.Sprintf("bean-candidates/run-%d/%s", v.Run, coding.Path)} {
		if _, e = host.Read(p); !errors.Is(e, os.ErrNotExist) {
			return domain.Changed
		}
	}
	return nil
}

// A stopped worker is an explicit owner observation. Independently verify the
// project bytes and the absence of any previous writeback before reserving work.
func (s *Store) CheckRetry(ctx context.Context, id int, old, hash, evidence, actor string, host *project.Host) (c domain.RetryCheck, err error) {
	if actor != "owner" {
		return c, domain.Denied
	}
	if !domain.ValidRequestKey(old) || !domain.ValidDigest(hash) || strings.TrimSpace(evidence) == "" || len(evidence) > 512 || strings.IndexFunc(evidence, unicode.IsControl) >= 0 {
		return c, domain.Invalid
	}
	_, err = s.change(ctx, id, func(tx pgx.Tx, v record) error {
		history, e := readCheck(tx.QueryRow(ctx, "SELECT "+checkColumns+" FROM bean_retry_checks WHERE run_id=$1 AND previous_attempt=$2", id, old))
		switch {
		case e == nil:
			if history.Hash != hash || history.Evidence != evidence {
				return domain.KeyConflict
			}
			c = history
			return nil
		case !errors.Is(e, pgx.ErrNoRows):
			return e
		}
		if v.Attempt != old {
			return domain.WrongAttempt
		}
		if !v.active {
			return domain.Unapproved
		}
		if v.Spec.Operation != coding.Operation || v.RunState != "needs_check" || v.IssueState != "open" || v.OutputHash != "" || v.WriteState != "pending" {
			return domain.WrongState
		}
		if hash != v.InputHash {
			return domain.BadArtifact
		}
		if e = retryFiles(host, v); e != nil {
			return e
		}
		next := rand.Text()
		c, e = readCheck(tx.QueryRow(ctx, "INSERT INTO bean_retry_checks(run_id,previous_attempt,next_attempt,input_digest,evidence,checked_by) VALUES($1,$2,$3,$4,$5,$6) RETURNING "+checkColumns, id, old, next, hash, evidence, actor))
		if e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, "UPDATE bean_runs SET state='retry_ready',attempt_id=$1 WHERE id=$2", next, id); e != nil {
			return e
		}
		return event(ctx, tx, v.Revision, id, "retry_checked", actor)
	})
	return c, err
}
