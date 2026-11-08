// Package repo — исходящий адаптер модуля device/runtime к PostgreSQL:
// команды устройствам в схеме runtime (R1.2.3). Привязанные устройства для
// засева индекса обхода модуль с R2.5.5 получает от Device Identity через
// порт (adapter/registry), а не чтением devices.devices.
package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/runtime/app/commands"
	"alveola/internal/device/runtime/domain"
)

// Commands — commands.Repository над runtime.device_commands (R1.2.3).
// SQL-строкой: у схемы runtime нет моделей Bob (единственная таблица
// модуля с данными, набор запросов виден целиком).
type Commands struct{}

var _ commands.Repository = Commands{}

const commandColumns = `command_id, tenant_id, device_id, kind, state, telemetry_interval_sec, failure_reason,
	requested_by_type, requested_by_id, idempotency_key, created_at, published_at, applied_at, expires_at`

func scanCommand(row pgx.Row) (domain.Command, error) {
	var (
		c                    domain.Command
		interval             *int32
		reason, actorID, key *string
		published, applied   *time.Time
	)
	if err := row.Scan(&c.ID, &c.TenantID, &c.DeviceID, &c.Kind, &c.State, &interval, &reason, &c.RequestedBy.Type,
		&actorID, &key, &c.CreatedAt, &published, &applied, &c.ExpiresAt); err != nil {
		return domain.Command{}, err
	}
	if interval != nil {
		c.TelemetryIntervalSec = *interval
	}
	c.FailureReason = deref(reason)
	c.RequestedBy.ID = deref(actorID)
	c.IdempotencyKey = deref(key)
	if published != nil {
		c.PublishedAt = published.UTC()
	}
	if applied != nil {
		c.AppliedAt = applied.UTC()
	}
	c.CreatedAt, c.ExpiresAt = c.CreatedAt.UTC(), c.ExpiresAt.UTC()
	return c, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func interval(c domain.Command) *int32 {
	if c.Kind != domain.CommandSetTelemetryInterval {
		return nil
	}
	v := c.TelemetryIntervalSec
	return &v
}

// Insert — новая команда.
func (Commands) Insert(ctx context.Context, tx pgx.Tx, c domain.Command) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO runtime.device_commands (command_id, tenant_id, device_id, kind, state, telemetry_interval_sec,
		    failure_reason, requested_by_type, requested_by_id, idempotency_key, created_at, published_at, applied_at,
		    expires_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $11)`,
		c.ID, c.TenantID, c.DeviceID, string(c.Kind), string(c.State), interval(c), nullable(c.FailureReason),
		c.RequestedBy.Type, nullable(c.RequestedBy.ID), nullable(c.IdempotencyKey), c.CreatedAt.UTC(),
		nullTime(c.PublishedAt), nullTime(c.AppliedAt), c.ExpiresAt.UTC())
	if err != nil {
		return fmt.Errorf("runtime.device_commands: запись: %w", err)
	}
	return nil
}

// Update — состояние, применённое значение, причина и моменты команды.
func (Commands) Update(ctx context.Context, tx pgx.Tx, c domain.Command) error {
	tag, err := tx.Exec(ctx, `
		UPDATE runtime.device_commands
		SET state = $2, telemetry_interval_sec = $3, failure_reason = $4, published_at = $5, applied_at = $6,
		    updated_at = now()
		WHERE command_id = $1`,
		c.ID, string(c.State), interval(c), nullable(c.FailureReason), nullTime(c.PublishedAt), nullTime(c.AppliedAt))
	if err != nil {
		return fmt.Errorf("runtime.device_commands: изменение: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("runtime.device_commands: нет команды %s", c.ID)
	}
	return nil
}

// Get — команда организации контекста; false — её нет (или она чужая:
// политика скрывает строки других организаций).
func (Commands) Get(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Command, bool, error) {
	c, err := scanCommand(tx.QueryRow(ctx, `SELECT `+commandColumns+` FROM runtime.device_commands WHERE command_id = $1`, id))
	return one(c, err)
}

// ByIdempotencyKey — команда устройства, поставленная с ключом key.
func (Commands) ByIdempotencyKey(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, key string) (domain.Command, bool, error) {
	c, err := scanCommand(tx.QueryRow(ctx, `SELECT `+commandColumns+` FROM runtime.device_commands
		WHERE device_id = $1 AND idempotency_key = $2`, deviceID, key))
	return one(c, err)
}

// Pending — commands.Repository.
func (Commands) Pending(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID) ([]domain.Command, error) {
	return many(tx.Query(ctx, `SELECT `+commandColumns+` FROM runtime.device_commands
		WHERE device_id = $1 AND state IN ('ACCEPTED', 'PUBLISHED')
		ORDER BY command_id FOR UPDATE`, deviceID))
}

// List — commands.Repository.
func (Commands) List(ctx context.Context, tx pgx.Tx, deviceID, before uuid.UUID, limit int) ([]domain.Command, error) {
	if before == uuid.Nil {
		return many(tx.Query(ctx, `SELECT `+commandColumns+` FROM runtime.device_commands
			WHERE device_id = $1 ORDER BY command_id DESC LIMIT $2`, deviceID, limit))
	}
	return many(tx.Query(ctx, `SELECT `+commandColumns+` FROM runtime.device_commands
		WHERE device_id = $1 AND command_id < $2 ORDER BY command_id DESC LIMIT $3`, deviceID, before, limit))
}

// PendingDevices — commands.Repository: под ролью alveola_runtime_seeder
// видны только недоставленные команды и только три колонки (И-22).
func (Commands) PendingDevices(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT device_id FROM runtime.device_commands
		WHERE state = 'ACCEPTED' AND expires_at > now()`)
	if err != nil {
		return nil, fmt.Errorf("runtime.device_commands: устройства с недоставленными командами: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("runtime.device_commands: устройства с недоставленными командами: %w", err)
	}
	return ids, nil
}

func one(c domain.Command, err error) (domain.Command, bool, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Command{}, false, nil
	}
	if err != nil {
		return domain.Command{}, false, fmt.Errorf("runtime.device_commands: чтение: %w", err)
	}
	return c, true, nil
}

func many(rows pgx.Rows, err error) ([]domain.Command, error) {
	if err != nil {
		return nil, fmt.Errorf("runtime.device_commands: перечень: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Command, error) { return scanCommand(r) })
	if err != nil {
		return nil, fmt.Errorf("runtime.device_commands: перечень: %w", err)
	}
	return out, nil
}

// DeleteTenant — commands.Repository: команды организации контекста
// транзакции; политика eraser_delete пропускает только её строки, условие
// — тот же контекст (второй барьер на случай снятого RLS).
func (Commands) DeleteTenant(ctx context.Context, tx pgx.Tx) (int64, error) {
	tag, err := tx.Exec(ctx, `
		DELETE FROM runtime.device_commands
		WHERE tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid`)
	if err != nil {
		return 0, fmt.Errorf("runtime.device_commands: удаление команд организации: %w", err)
	}
	return tag.RowsAffected(), nil
}
