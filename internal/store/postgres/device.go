package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

func newDeviceSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", domain.Unavailable
	}
	return hex.EncodeToString(b[:]), nil
}

// The single ledger row serializes all pairing writes, including writes for a
// device that does not yet exist. Acquire it before inspecting device state.
func lockDeviceLedger(ctx context.Context, tx pgx.Tx) error {
	var latest int
	return tx.QueryRow(ctx, "SELECT latest FROM bean_v2_thread WHERE id='main' FOR UPDATE").Scan(&latest)
}

func deviceWrite(ctx context.Context, s *Store, fn func(pgx.Tx) error) error {
	// After waiting for the ledger lock, each statement needs a fresh snapshot.
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
	switch err {
	case nil, domain.AlreadyPaired, domain.InvalidPairing, domain.Missing:
		return err
	default:
		return domain.Unavailable
	}
}

func (s *Store) PairCode(ctx context.Context, actor, device string, ttl int) (domain.PairCode, error) {
	var out domain.PairCode
	if actor != "owner" {
		return out, domain.Denied
	}
	if ttl == 0 {
		ttl = 300
	}
	if ttl < 1 || ttl > 300 || !domain.ValidRequestKey(device) {
		return out, domain.Invalid
	}
	err := deviceWrite(ctx, s, func(tx pgx.Tx) error {
		if err := lockDeviceLedger(ctx, tx); err != nil {
			return err
		}
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bean_devices
			WHERE thread_id=$1 AND device=$2 AND revoked_at IS NULL)`, domain.Thread, device).Scan(&active); err != nil {
			return err
		}
		if active {
			return domain.AlreadyPaired
		}
		if _, err := tx.Exec(ctx, `UPDATE bean_pairing_codes SET invalidated_at=clock_timestamp()
			WHERE thread_id=$1 AND device=$2 AND redeemed_at IS NULL AND invalidated_at IS NULL`, domain.Thread, device); err != nil {
			return err
		}
		code, err := newDeviceSecret()
		if err != nil {
			return err
		}
		// Independently sample a public lifecycle identifier, never an auth credential.
		generation, err := newDeviceSecret()
		if err != nil || generation == code || generation == device {
			return domain.Unavailable
		}
		if _, err = tx.Exec(ctx, `INSERT INTO bean_pairing_codes(hash,thread_id,device,generation,expires_at)
			VALUES ($1,$2,$3,$4,clock_timestamp()+($5::int * interval '1 second'))`, domain.Hash([]byte(code)), domain.Thread, device, generation, ttl); err != nil {
			return err
		}
		out = domain.PairCode{Code: code, Device: device, Generation: generation}
		return nil
	})
	if err != nil {
		return domain.PairCode{}, err
	}
	return out, nil
}

func (s *Store) Redeem(ctx context.Context, code string) (domain.DeviceSession, error) {
	var out domain.DeviceSession
	if !domain.ValidDigest(code) {
		return out, domain.InvalidPairing
	}
	err := deviceWrite(ctx, s, func(tx pgx.Tx) error {
		if err := lockDeviceLedger(ctx, tx); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `UPDATE bean_pairing_codes SET redeemed_at=clock_timestamp()
			WHERE hash=$1 AND thread_id=$2 AND redeemed_at IS NULL AND invalidated_at IS NULL
			AND expires_at>clock_timestamp() RETURNING thread_id,device,generation`, domain.Hash([]byte(code)), domain.Thread).Scan(&out.Thread, &out.Device, &out.Generation)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.InvalidPairing
		}
		if err != nil {
			return err
		}
		out.Ticket, err = newDeviceSecret()
		if err != nil || out.Ticket == code || out.Ticket == out.Generation || out.Ticket == out.Device {
			return domain.Unavailable
		}
		// The primary key includes revoked digests, so a collision cannot reissue an old ticket.
		_, err = tx.Exec(ctx, `INSERT INTO bean_devices(hash,thread_id,device,generation) VALUES ($1,$2,$3,$4)`, domain.Hash([]byte(out.Ticket)), out.Thread, out.Device, out.Generation)
		return err
	})
	if err != nil {
		return domain.DeviceSession{}, err
	}
	return out, nil
}

func (s *Store) Device(ctx context.Context, ticket string) (domain.DeviceIdentity, error) {
	var out domain.DeviceIdentity
	if !domain.ValidDigest(ticket) {
		return out, domain.InvalidDeviceTicket
	}
	err := s.Pool.QueryRow(ctx, `SELECT thread_id,device FROM bean_devices
		WHERE hash=$1 AND thread_id=$2 AND revoked_at IS NULL`, domain.Hash([]byte(ticket)), domain.Thread).Scan(&out.Thread, &out.Device)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.DeviceIdentity{}, domain.InvalidDeviceTicket
	}
	if err != nil {
		return domain.DeviceIdentity{}, domain.Unavailable
	}
	out.Role = "worker"
	return out, nil
}

func lockWorkflowDevice(ctx context.Context, tx pgx.Tx, ticket string) (device, generation string, err error) {
	if err = lockDeviceLedger(ctx, tx); err != nil {
		return "", "", err
	}
	err = tx.QueryRow(ctx, `SELECT device,generation FROM bean_devices
		WHERE hash=$1 AND thread_id=$2 AND revoked_at IS NULL`, domain.Hash([]byte(ticket)), domain.Thread).Scan(&device, &generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", domain.InvalidDeviceTicket
	}
	if err != nil {
		return "", "", err
	}
	if !domain.ValidRequestKey(device) || !domain.ValidDigest(generation) || device == ticket || generation == ticket {
		return "", "", domain.InvalidDeviceTicket
	}
	return device, generation, nil
}

// A known generation stays addressable after revocation or replacement.
func (s *Store) RevokeDevice(ctx context.Context, actor, device, generation string) error {
	if actor != "owner" {
		return domain.Denied
	}
	if !domain.ValidRequestKey(device) || !domain.ValidDigest(generation) {
		return domain.Invalid
	}
	return deviceWrite(ctx, s, func(tx pgx.Tx) error {
		if err := lockDeviceLedger(ctx, tx); err != nil {
			return err
		}
		var known bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bean_pairing_codes
			WHERE thread_id=$1 AND device=$2 AND generation=$3)`, domain.Thread, device, generation).Scan(&known); err != nil {
			return err
		}
		if !known {
			return domain.Missing
		}
		if _, err := tx.Exec(ctx, `UPDATE bean_pairing_codes SET invalidated_at=clock_timestamp()
			WHERE thread_id=$1 AND device=$2 AND generation=$3 AND redeemed_at IS NULL AND invalidated_at IS NULL`, domain.Thread, device, generation); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE bean_devices SET revoked_at=clock_timestamp()
			WHERE thread_id=$1 AND device=$2 AND generation=$3 AND revoked_at IS NULL`, domain.Thread, device, generation)
		return err
	})
}
