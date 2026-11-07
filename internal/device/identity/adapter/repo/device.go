// Package repo — исходящий адаптер модуля device/identity к PostgreSQL
// (схема devices; C4 L4 10f/13-device-repository.puml). Модели Bob в
// models/ и dberrors/ порождает make gen-db.
package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"alveola/internal/device/identity/adapter/repo/dberrors"
	"alveola/internal/device/identity/adapter/repo/models"
	"alveola/internal/device/identity/app/registry"
	"alveola/internal/device/identity/app/tenantstatus"
	"alveola/internal/device/identity/app/validate"
	"alveola/internal/device/identity/domain"
	"alveola/internal/platform/pg"
)

// DeviceRepo — устройства в devices.devices. Методы работают в транзакции
// вызывающего: Insert — в InTenantTx организации устройства, Head — в
// InSystemTx под ролью alveola_validator (И-4).
type DeviceRepo struct{}

var (
	_ registry.Repository     = DeviceRepo{}
	_ validate.Repository     = DeviceRepo{}
	_ tenantstatus.Repository = DeviceRepo{}
)

// NewDeviceRepo возвращает репозиторий.
func NewDeviceRepo() DeviceRepo { return DeviceRepo{} }

// Insert добавляет устройство. Занятый серийный номер —
// domain.ErrDuplicateSerial.
func (DeviceRepo) Insert(ctx context.Context, tx pgx.Tx, d domain.Device) error {
	status, tenantStatus := string(d.Status), string(d.TenantStatus)
	provisioned := d.ProvisionedAt.UTC()
	_, err := models.Devices.Insert(&models.DeviceSetter{
		DeviceID:                      &d.ID,
		TenantID:                      nullUUID(d.TenantID),
		SiteID:                        nullUUID(d.SiteID),
		SerialNumber:                  &d.Serial,
		Room:                          &sql.Null[string]{V: d.Room, Valid: d.Room != ""},
		Status:                        &status,
		TenantStatus:                  &sql.Null[string]{V: tenantStatus, Valid: tenantStatus != ""},
		RequestedTelemetryIntervalSec: &d.RequestedTelemetryIntervalSec,
		BindingGeneration:             &d.BindingGeneration,
		RetentionDays:                 &sql.Null[int32]{V: d.RetentionDays, Valid: d.RetentionDays > 0},
		ProvisionedAt:                 &provisioned,
		BoundAt:                       &sql.Null[time.Time]{V: d.BoundAt.UTC(), Valid: !d.BoundAt.IsZero()},
	}).Exec(ctx, pg.Bob(tx))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && dberrors.DeviceErrors.ErrUniqueDevicesSerialNumberKey.Is(pgErr) {
		return domain.ErrDuplicateSerial
	}
	if err != nil {
		return fmt.Errorf("devices.devices: вставка: %w", err)
	}
	return nil
}

// CountBound — registry.Repository: привязанные устройства организации
// контекста (под политикой видны только её строки).
func (DeviceRepo) CountBound(ctx context.Context, tx pgx.Tx) (int, error) {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM devices.devices WHERE status = 'BOUND'`).Scan(&n); err != nil {
		return 0, fmt.Errorf("devices.devices: число устройств: %w", err)
	}
	return n, nil
}

// SetTenantStatus — tenantstatus.Repository: копия статуса организации
// контекста у всех её устройств.
func (DeviceRepo) SetTenantStatus(ctx context.Context, tx pgx.Tx, status domain.TenantStatus) (int64, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE devices.devices SET tenant_status = $1
		WHERE tenant_id IS NOT NULL AND tenant_status IS DISTINCT FROM $1`, string(status))
	if err != nil {
		return 0, fmt.Errorf("devices.devices: статус организации: %w", err)
	}
	return tag.RowsAffected(), nil
}

// SetTelemetryInterval — interval.Repository (R1.2.3): запрошенное и/или
// подтверждённое значение интервала устройства организации контекста.
func (DeviceRepo) SetTelemetryInterval(ctx context.Context, tx pgx.Tx, deviceID uuid.UUID, requested, reported *int32) (bool, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE devices.devices
		SET requested_telemetry_interval_sec = coalesce($2, requested_telemetry_interval_sec),
		    reported_telemetry_interval_sec = coalesce($3, reported_telemetry_interval_sec)
		WHERE device_id = $1`, deviceID, requested, reported)
	if err != nil {
		return false, fmt.Errorf("devices.devices: интервал передачи показаний: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Head читает колонки строки И-4 реестра служебных доступов — и только
// их: роли alveola_validator выдан SELECT на семь колонок, и запрос любой
// другой (в том числе SELECT *, который строит модель Bob) отклоняется
// правами. Поэтому — SQL-строкой с явным перечнем.
func (DeviceRepo) Head(ctx context.Context, tx pgx.Tx, id uuid.UUID) (domain.Head, error) {
	var (
		h            domain.Head
		tenantID     *uuid.UUID
		siteID       *uuid.UUID
		status       string
		tenantStatus *string
		retention    *int32
	)
	err := tx.QueryRow(ctx, `
		SELECT device_id, tenant_id, site_id, status, binding_generation, tenant_status, retention_days
		FROM devices.devices
		WHERE device_id = $1`, id).
		Scan(&h.DeviceID, &tenantID, &siteID, &status, &h.BindingGeneration, &tenantStatus, &retention)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Head{}, domain.ErrDeviceNotFound
	}
	if err != nil {
		return domain.Head{}, fmt.Errorf("devices.devices: разрешение устройства: %w", err)
	}
	h.Status = domain.Status(status)
	if tenantID != nil {
		h.TenantID = *tenantID
	}
	if siteID != nil {
		h.SiteID = *siteID
	}
	if tenantStatus != nil {
		h.TenantStatus = domain.TenantStatus(*tenantStatus)
	}
	if retention != nil {
		h.RetentionDays = *retention
	}
	return h, nil
}

// Heads — Head для каждого из ids одним запросом (ResolveDevices, R2.5.3).
// Неизвестных устройств в ответе нет.
func (DeviceRepo) Heads(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) (map[uuid.UUID]domain.Head, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, tenant_id, site_id, status, binding_generation, tenant_status, retention_days
		FROM devices.devices
		WHERE device_id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("devices.devices: разрешение устройств: %w", err)
	}
	defer rows.Close()
	out := make(map[uuid.UUID]domain.Head, len(ids))
	for rows.Next() {
		var (
			h            domain.Head
			tenantID     *uuid.UUID
			siteID       *uuid.UUID
			status       string
			tenantStatus *string
			retention    *int32
		)
		if err := rows.Scan(&h.DeviceID, &tenantID, &siteID, &status, &h.BindingGeneration, &tenantStatus,
			&retention); err != nil {
			return nil, fmt.Errorf("devices.devices: разрешение устройств: %w", err)
		}
		h.Status = domain.Status(status)
		if tenantID != nil {
			h.TenantID = *tenantID
		}
		if siteID != nil {
			h.SiteID = *siteID
		}
		if tenantStatus != nil {
			h.TenantStatus = domain.TenantStatus(*tenantStatus)
		}
		if retention != nil {
			h.RetentionDays = *retention
		}
		out[h.DeviceID] = h
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("devices.devices: разрешение устройств: %w", err)
	}
	return out, nil
}

func nullUUID(id uuid.UUID) *sql.Null[uuid.UUID] {
	return &sql.Null[uuid.UUID]{V: id, Valid: id != uuid.Nil}
}
