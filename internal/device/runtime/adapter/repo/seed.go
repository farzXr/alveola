// Package repo — исходящий адаптер модуля device/runtime к PostgreSQL:
// чтение привязанных устройств реестра для засева индекса обхода (C4 L4
// 10f/13, BoundDeviceLister; строка И-8 реестра служебных доступов).
// Своих таблиц у модуля нет; читать таблицу другого модуля может
// несколько сервисов, писать — только владелец (06-data-contracts.md,
// раздел 4.2).
package repo

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/runtime/app/liveness"
	"alveola/internal/device/runtime/domain"
)

// BoundDevices — liveness.BoundLister.
type BoundDevices struct{}

var _ liveness.BoundLister = BoundDevices{}

// ListBound — привязанные устройства всех организаций. Транзакция — под
// ролью alveola_liveness_seeder: она видит только привязанные строки
// (USING (tenant_id IS NOT NULL)) и только четыре колонки — поэтому
// SQL-строкой с явным перечнем.
func (BoundDevices) ListBound(ctx context.Context, tx pgx.Tx) ([]domain.DeviceRef, error) {
	rows, err := tx.Query(ctx, `
		SELECT device_id, tenant_id, site_id FROM devices.devices WHERE status = 'BOUND'`)
	if err != nil {
		return nil, fmt.Errorf("devices.devices: привязанные устройства: %w", err)
	}
	refs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.DeviceRef, error) {
		var (
			ref  domain.DeviceRef
			site *uuid.UUID
		)
		if err := r.Scan(&ref.DeviceID, &ref.TenantID, &site); err != nil {
			return domain.DeviceRef{}, err
		}
		if site != nil {
			ref.SiteID = *site
		}
		return ref, nil
	})
	if err != nil {
		return nil, fmt.Errorf("devices.devices: привязанные устройства: %w", err)
	}
	return refs, nil
}
