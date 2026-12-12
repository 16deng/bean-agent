package postgres

import (
	"context"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

// CheckWorkflowDevice verifies the operator-selected local state at service
// startup. It does not replace the locked check on each workflow request.
func (s *Store) CheckWorkflowDevice(ctx context.Context, session domain.DeviceSession) error {
	if session.Thread != domain.Thread || !domain.ValidDigest(session.Ticket) {
		return domain.InvalidDeviceTicket
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		name, generation, err := lockWorkflowDevice(ctx, tx, session.Ticket)
		if err != nil {
			return err
		}
		if session.Device != name || session.Generation != generation {
			return domain.InvalidDeviceTicket
		}
		return nil
	})
}
