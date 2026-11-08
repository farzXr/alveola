package repo

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/app/bound"
	"alveola/internal/device/identity/app/relations"
	"alveola/internal/device/identity/domain"
	"alveola/internal/device/identity/port"
)

var (
	_ relations.Devices = DeviceRepo{}
	_ bound.Repository  = DeviceRepo{}
)

// BoundPage — bound.Repository (R2.5.5): страница привязанных устройств
// для засева индекса обхода Device Runtime; роль та же, что у Placements.
func (DeviceRepo) BoundPage(ctx context.Context, tx pgx.Tx, after uuid.UUID, limit int) ([]port.BoundDevice, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, tenant_id, site_id FROM devices.devices
		WHERE status = 'BOUND' AND device_id > $1 ORDER BY device_id LIMIT $2`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("devices.devices: привязанные устройства: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (port.BoundDevice, error) {
		var (
			d    port.BoundDevice
			site *uuid.UUID
		)
		if err := r.Scan(&d.DeviceID, &d.TenantID, &site); err != nil {
			return port.BoundDevice{}, err
		}
		if site != nil {
			d.SiteID = *site
		}
		return d, nil
	})
	if err != nil {
		return nil, fmt.Errorf("devices.devices: привязанные устройства: %w", err)
	}
	return out, nil
}

// Placements — relations.Devices: организация и площадка всех
// привязанных устройств — источник истины отношений device#organization
// и device#site (R1.3.4). Под ролью alveola_liveness_seeder (И-8): она
// видит только привязанные строки и только четыре колонки — поэтому
// SQL-строкой с явным перечнем. Блокированное устройство отношения
// сохраняет (authorization-model.md, раздел 4), поэтому статус не
// отбирается.
func (DeviceRepo) Placements(ctx context.Context, tx pgx.Tx) ([]relations.Placement, error) {
	rows, err := tx.Query(ctx, `SELECT device_id, tenant_id, site_id FROM devices.devices WHERE tenant_id IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("devices.devices: размещение устройств: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (relations.Placement, error) {
		var (
			p    relations.Placement
			site *uuid.UUID
		)
		if err := r.Scan(&p.DeviceID, &p.TenantID, &site); err != nil {
			return relations.Placement{}, err
		}
		if site != nil {
			p.SiteID = *site
		}
		return p, nil
	})
	if err != nil {
		return nil, fmt.Errorf("devices.devices: размещение устройств: %w", err)
	}
	return out, nil
}

// CountBySite — app.Repository: закреплённые устройства организации
// контекста по площадкам ids (Site.device_count, R1.3.5); площадки без
// устройств — 0.
func (DeviceRepo) CountBySite(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) (map[uuid.UUID]int32, error) {
	out := make(map[uuid.UUID]int32, len(ids))
	for _, id := range ids {
		out[id] = 0
	}
	rows, err := tx.Query(ctx, `
		SELECT site_id, count(*) FROM devices.devices WHERE site_id = ANY($1) GROUP BY site_id`, ids)
	if err != nil {
		return nil, fmt.Errorf("devices.devices: устройства площадок: %w", err)
	}
	var (
		id uuid.UUID
		n  int32
	)
	_, err = pgx.ForEachRow(rows, []any{&id, &n}, func() error {
		out[id] = n
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("devices.devices: устройства площадок: %w", err)
	}
	return out, nil
}

// SetSite — binding.Repository: площадка привязанного устройства
// организации контекста (uuid.Nil — открепить) под рабочей ролью: строка
// уже принадлежит организации, и политика tenant_isolation пропускает
// изменение (R1.3.5). Возвращает устройство до изменения; нет или не
// привязано — domain.ErrDeviceNotFound.
func (DeviceRepo) SetSite(ctx context.Context, tx pgx.Tx, deviceID, siteID uuid.UUID) (domain.Device, error) {
	var site *uuid.UUID
	if siteID != uuid.Nil {
		site = &siteID
	}
	var before *uuid.UUID
	err := tx.QueryRow(ctx, `
		UPDATE devices.devices d SET site_id = $2
		FROM (SELECT device_id, site_id FROM devices.devices WHERE device_id = $1 AND status = 'BOUND' FOR UPDATE) old
		WHERE d.device_id = old.device_id
		RETURNING old.site_id`, deviceID, site).Scan(&before)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Device{}, domain.ErrDeviceNotFound
	}
	if err != nil {
		return domain.Device{}, fmt.Errorf("devices.devices: площадка устройства: %w", err)
	}
	d, err := DeviceRepo{}.Get(ctx, tx, deviceID)
	if err != nil {
		return domain.Device{}, err
	}
	d.SiteID = uuid.Nil
	if before != nil {
		d.SiteID = *before
	}
	return d, nil
}
