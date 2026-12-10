package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// Events ports the bounded, metadata-only event projection from AW MainPacket.
// A single snapshot binds the watermark to the rows returned on this page.
func (s *Store) Events(ctx context.Context, after int64) (domain.EventPage, error) {
	if after < 0 {
		return domain.EventPage{}, domain.Invalid
	}
	packet := domain.EventPage{Thread: domain.Thread, NextAfter: after}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT seq FROM bean_event_clock WHERE thread_id=$1", domain.Thread).Scan(&packet.Watermark); err != nil {
			return err
		}
		if after > packet.Watermark {
			return domain.Invalid
		}
		rows, err := tx.Query(ctx, `SELECT thread_seq,kind,COALESCE(revision,0),COALESCE(run_id,0)
            FROM bean_events WHERE thread_seq>$1 ORDER BY thread_seq LIMIT $2`, after, domain.EventPageSize)
		if err != nil {
			return err
		}
		packet.Events, err = pgx.CollectRows(rows, pgx.RowToStructByPos[domain.DiscussionEvent])
		if err != nil {
			return err
		}
		if packet.Events == nil {
			packet.Events = []domain.DiscussionEvent{}
		}
		if n := len(packet.Events); n != 0 {
			packet.NextAfter = packet.Events[n-1].Seq
		}
		packet.More = packet.NextAfter < packet.Watermark
		return nil
	})
	if err != nil {
		return domain.EventPage{}, err
	}
	return packet, nil
}
