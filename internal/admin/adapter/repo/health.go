package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/admin/app/health"
	"alveola/internal/admin/domain"
	"alveola/internal/platform/pg"
)

// Health — инциденты и окна обслуживания платформы
// (1070201_audit_platform_incidents.sql, R1.7.2). Таблицы без tenant_id и
// без RLS: обращения — транзакцией рабочей роли без контекста
// организации (InPlatformTx). Запросы — SQL-строками: вставка открытого
// инцидента опирается на частичный уникальный индекс
// (ON CONFLICT … WHERE resolved_at IS NULL), которого построитель Bob не
// выражает, а выборки по периоду проще прочитать целиком.
type Health struct {
	pool *pg.Pool
}

var _ health.Repository = (*Health)(nil)

// NewHealth — хранилище сводки над пулом приложения.
func NewHealth(pool *pg.Pool) *Health { return &Health{pool: pool} }

const incidentColumns = `incident_id, source, COALESCE(alert_key, ''), COALESCE(alert_name, ''),
	severity, impact, summary, started_at, resolved_at`

// RecordAlert — health.Repository.
func (h *Health) RecordAlert(ctx context.Context, inc domain.Incident) (uuid.UUID, error) {
	var id uuid.UUID
	err := h.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		if inc.ResolvedAt == nil {
			// Открытый инцидент ключа — один (platform_incidents_open_alert_idx):
			// повторное уведомление и вторая реплика попадают в него же.
			if _, err := tx.Exec(ctx, `
				INSERT INTO audit.platform_incidents
					(incident_id, source, alert_key, alert_name, severity, impact, summary, started_at)
				VALUES ($1, 'ALERT', $2, $3, $4, $5, $6, $7)
				ON CONFLICT (alert_key) WHERE resolved_at IS NULL DO NOTHING`,
				inc.ID, inc.AlertKey, inc.AlertName, string(inc.Severity), string(inc.Impact), inc.Summary,
				inc.StartedAt); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `
				SELECT incident_id FROM audit.platform_incidents
				WHERE alert_key = $1 AND resolved_at IS NULL`, inc.AlertKey).Scan(&id)
		}
		err := tx.QueryRow(ctx, `
			UPDATE audit.platform_incidents SET resolved_at = GREATEST(started_at, $2)
			WHERE alert_key = $1 AND resolved_at IS NULL
			RETURNING incident_id`, inc.AlertKey, *inc.ResolvedAt).Scan(&id)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// Уведомление о срабатывании не дошло (приложение было
		// недоступно): завершённый инцидент записывается один раз на ключ
		// и начало — повтор уведомления о завершении его не дублирует.
		err = tx.QueryRow(ctx, `
			SELECT incident_id FROM audit.platform_incidents
			WHERE alert_key = $1 AND started_at = $2`, inc.AlertKey, inc.StartedAt).Scan(&id)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		id = inc.ID
		_, err = tx.Exec(ctx, `
			INSERT INTO audit.platform_incidents
				(incident_id, source, alert_key, alert_name, severity, impact, summary, started_at, resolved_at)
			VALUES ($1, 'ALERT', $2, $3, $4, $5, $6, $7, $8)`,
			inc.ID, inc.AlertKey, inc.AlertName, string(inc.Severity), string(inc.Impact), inc.Summary,
			inc.StartedAt, *inc.ResolvedAt)
		return err
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("audit.platform_incidents: оповещение %s: %w", inc.AlertName, err)
	}
	return id, nil
}

// OpenManual — health.Repository.
func (h *Health) OpenManual(ctx context.Context, inc domain.Incident) error {
	err := h.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO audit.platform_incidents (incident_id, source, severity, impact, summary, started_at)
			VALUES ($1, 'MANUAL', $2, $3, $4, $5)`,
			inc.ID, string(inc.Severity), string(inc.Impact), inc.Summary, inc.StartedAt)
		return err
	})
	if err != nil {
		return fmt.Errorf("audit.platform_incidents: объявление инцидента: %w", err)
	}
	return nil
}

// Resolve — health.Repository.
func (h *Health) Resolve(ctx context.Context, id uuid.UUID, at time.Time) error {
	return h.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE audit.platform_incidents SET resolved_at = GREATEST(started_at, $2)
			WHERE incident_id = $1 AND resolved_at IS NULL`, id, at)
		if err != nil {
			return fmt.Errorf("audit.platform_incidents: завершение %s: %w", id, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: открытого инцидента %s нет", domain.ErrIncidentNotFound, id)
		}
		return nil
	})
}

// Incidents — health.Repository.
func (h *Health) Incidents(ctx context.Context, since time.Time) ([]domain.Incident, error) {
	var out []domain.Incident
	err := h.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+incidentColumns+`
			FROM audit.platform_incidents
			WHERE resolved_at IS NULL OR resolved_at >= $1
			ORDER BY started_at`, since)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Incident, error) {
			var i domain.Incident
			var source, severity, impact string
			err := r.Scan(&i.ID, &source, &i.AlertKey, &i.AlertName, &severity, &impact, &i.Summary,
				&i.StartedAt, &i.ResolvedAt)
			i.Source, i.Severity, i.Impact = domain.IncidentSource(source), domain.Severity(severity), domain.Impact(impact)
			return i, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("audit.platform_incidents: выборка: %w", err)
	}
	return out, nil
}

// AddWindow — health.Repository.
func (h *Health) AddWindow(ctx context.Context, w domain.MaintenanceWindow) error {
	err := h.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO audit.maintenance_windows
				(window_id, starts_at, ends_at, description, critical_delivery_preserved, announced_at)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			w.ID, w.From, w.To, w.Description, w.CriticalDeliveryPreserved, w.AnnouncedAt)
		return err
	})
	if err != nil {
		return fmt.Errorf("audit.maintenance_windows: объявление: %w", err)
	}
	return nil
}

// CancelWindow — health.Repository.
func (h *Health) CancelWindow(ctx context.Context, id uuid.UUID, at time.Time) error {
	return h.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE audit.maintenance_windows SET cancelled_at = $2
			WHERE window_id = $1 AND cancelled_at IS NULL`, id, at)
		if err != nil {
			return fmt.Errorf("audit.maintenance_windows: отмена %s: %w", id, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: окна %s нет", domain.ErrWindowNotFound, id)
		}
		return nil
	})
}

// Windows — health.Repository.
func (h *Health) Windows(ctx context.Context, since time.Time) ([]domain.MaintenanceWindow, error) {
	var out []domain.MaintenanceWindow
	err := h.pool.InPlatformTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT window_id, starts_at, ends_at, description, critical_delivery_preserved, announced_at
			FROM audit.maintenance_windows
			WHERE cancelled_at IS NULL AND ends_at >= $1
			ORDER BY starts_at`, since)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.MaintenanceWindow, error) {
			var w domain.MaintenanceWindow
			err := r.Scan(&w.ID, &w.From, &w.To, &w.Description, &w.CriticalDeliveryPreserved, &w.AnnouncedAt)
			return w, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("audit.maintenance_windows: выборка: %w", err)
	}
	return out, nil
}
