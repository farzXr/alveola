package repo

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"alveola/internal/device/identity/app/relations"
)

var _ relations.Devices = DeviceRepo{}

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
