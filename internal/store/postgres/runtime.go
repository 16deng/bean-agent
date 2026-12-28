package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/jackc/pgx/v5"
)

const runtimeColumns = `runtime_id, device, driver, display_name, config_json, capabilities_json,
	orchestrator_disable_level, status, last_seen_at, created_at, updated_at`

const runtimeEffectiveStatusSQL = `CASE
	WHEN r.status = 'disabled' THEN 'disabled'
	WHEN NOT EXISTS (
		SELECT 1 FROM bean_devices d
		WHERE d.thread_id = 'ledger' AND d.device = r.device AND d.revoked_at IS NULL
	) THEN 'offline'
	WHEN r.last_seen_at < clock_timestamp() - interval '90 seconds' THEN 'offline'
	ELSE r.status
END`

func decodeRuntimeJSONObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil || out == nil {
		return nil, domain.BadArtifact
	}
	return out, nil
}

func scanRuntime(row pgx.Row) (domain.Runtime, error) {
	var out domain.Runtime
	var configRaw, capsRaw []byte
	if err := row.Scan(&out.RuntimeID, &out.Device, &out.Driver, &out.DisplayName,
		&configRaw, &capsRaw, &out.OrchestratorDisableLevel, &out.Status,
		&out.LastSeenAt, &out.CreatedAt, &out.UpdatedAt); err != nil {
		return domain.Runtime{}, err
	}
	out.LastSeenAt = out.LastSeenAt.UTC()
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	config, err := decodeRuntimeJSONObject(configRaw)
	if err != nil {
		return domain.Runtime{}, err
	}
	capabilities, err := decodeRuntimeJSONObject(capsRaw)
	if err != nil {
		return domain.Runtime{}, err
	}
	out.ConfigJSON = config
	out.CapabilitiesJSON = capabilities
	if err := out.Validate(); err != nil {
		return domain.Runtime{}, domain.BadArtifact
	}
	return out, nil
}

// PutRuntime registers or refreshes a Runtime authenticated by a Device
// ticket. The device identity is derived only from the verified ticket.
func (s *Store) PutRuntime(ctx context.Context, ticket, runtimeID string, report domain.RuntimeReport) (domain.Runtime, error) {
	if !domain.ValidRuntimeID(runtimeID) {
		return domain.Runtime{}, domain.Invalid
	}
	normalized, err := report.Normalize()
	if err != nil {
		return domain.Runtime{}, err
	}
	configRaw, err := json.Marshal(normalized.ConfigJSON)
	if err != nil {
		return domain.Runtime{}, domain.Invalid
	}
	capsRaw, err := json.Marshal(normalized.CapabilitiesJSON)
	if err != nil {
		return domain.Runtime{}, domain.Invalid
	}
	var out domain.Runtime
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		device, _, err := lockWorkflowDevice(ctx, tx, ticket)
		if err != nil {
			return err
		}
		var existingDevice string
		lookupErr := tx.QueryRow(ctx, `SELECT device FROM bean_v2_runtimes WHERE runtime_id=$1 FOR UPDATE`,
			runtimeID).Scan(&existingDevice)
		switch {
		case lookupErr == nil:
			if existingDevice != device {
				return domain.Denied
			}
			row := tx.QueryRow(ctx, `UPDATE bean_v2_runtimes
				SET driver=$3, display_name=$4, config_json=$5::jsonb, capabilities_json=$6::jsonb,
					orchestrator_disable_level=$7,
					status=CASE WHEN status='disabled' THEN 'disabled' ELSE $8 END,
					last_seen_at=clock_timestamp(), updated_at=clock_timestamp()
				WHERE runtime_id=$1 AND device=$2
				RETURNING `+runtimeColumns,
				runtimeID, device, normalized.Driver, normalized.DisplayName, string(configRaw), string(capsRaw),
				normalized.OrchestratorDisableLevel, normalized.Status)
			out, err = scanRuntime(row)
			return mapResourceDBError(err)
		case errors.Is(lookupErr, pgx.ErrNoRows):
			row := tx.QueryRow(ctx, `INSERT INTO bean_v2_runtimes
				(runtime_id, device, driver, display_name, config_json, capabilities_json,
				 orchestrator_disable_level, status)
				VALUES ($1, $2, $3, $4, $5::jsonb, $6::jsonb, $7, $8)
				RETURNING `+runtimeColumns,
				runtimeID, device, normalized.Driver, normalized.DisplayName, string(configRaw), string(capsRaw),
				normalized.OrchestratorDisableLevel, normalized.Status)
			out, err = scanRuntime(row)
			return mapResourceDBError(err)
		default:
			return lookupErr
		}
	})
	if err != nil {
		return domain.Runtime{}, err
	}
	return out, nil
}

// SetRuntimeStatus lets the owner explicitly disable or enable a Runtime.
func (s *Store) SetRuntimeStatus(ctx context.Context, actor, runtimeID, status string) (domain.Runtime, error) {
	if actor != "owner" {
		return domain.Runtime{}, domain.Denied
	}
	if !domain.ValidRuntimeID(runtimeID) ||
		(status != domain.RuntimeStatusDisabled && status != domain.RuntimeStatusOnline) {
		return domain.Runtime{}, domain.Invalid
	}
	var out domain.Runtime
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := lockThread(ctx, tx); err != nil {
			return err
		}
		row := tx.QueryRow(ctx, `UPDATE bean_v2_runtimes
			SET status=$2, updated_at=clock_timestamp()
			WHERE runtime_id=$1
			RETURNING `+runtimeColumns, runtimeID, status)
		var err error
		out, err = scanRuntime(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Missing
		}
		return err
	})
	if err != nil {
		return domain.Runtime{}, err
	}
	return out, nil
}

// ListRuntimes returns all Runtimes with offline projection for revoked
// devices and heartbeats older than 90 seconds. Disabled stays disabled.
func (s *Store) ListRuntimes(ctx context.Context, actor string) ([]domain.Runtime, error) {
	if actor != "owner" && actor != "main" {
		return nil, domain.Denied
	}
	rows, err := s.Pool.Query(ctx, `SELECT r.runtime_id, r.device, r.driver, r.display_name,
		r.config_json, r.capabilities_json, r.orchestrator_disable_level,
		`+runtimeEffectiveStatusSQL+` AS effective_status,
		r.last_seen_at, r.created_at, r.updated_at
		FROM bean_v2_runtimes r ORDER BY r.runtime_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Runtime{}
	for rows.Next() {
		runtime, err := scanRuntime(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, runtime)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func mapResourceDBError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, domain.Invalid) || errors.Is(err, domain.BadArtifact) || errors.Is(err, domain.Unavailable) {
		return err
	}
	if code := pgErrorCode(err); code != "" {
		switch code {
		case "23505":
			return domain.KeyConflict
		case "23503":
			return domain.Missing
		case "23001":
			return domain.InUse
		case "23514", "22001", "22021", "22P05":
			return domain.Invalid
		}
	}
	return err
}
