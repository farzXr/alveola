// Package registry — исходящий адаптер модуля device/runtime к Device
// Identity (R2.5.5): привязанные устройства для засева индекса обхода
// (liveness.BoundLister; 10f/13, BoundDeviceLister) — постранично через
// порт deviceport.BoundDevices. В монолите порт — модуль в процессе, в
// сервисе device-runtime — клиент gRPC. Чтение devices.devices под ролью
// alveola_liveness_seeder (И-8) остаётся у владельца схемы.
package registry

import (
	"context"
	"fmt"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/device/runtime/app/liveness"
	"alveola/internal/device/runtime/domain"
)

// pageLimit — наибольшая страница контракта (alveola.common.v1.PageRequest).
const pageLimit = 200

// Bound — liveness.BoundLister поверх порта Device Identity.
type Bound struct {
	devices deviceport.BoundDevices
}

var _ liveness.BoundLister = Bound{}

// New возвращает адаптер.
func New(devices deviceport.BoundDevices) Bound { return Bound{devices: devices} }

// ListBound — liveness.BoundLister: все страницы подряд.
func (b Bound) ListBound(ctx context.Context) ([]domain.DeviceRef, error) {
	var (
		out    []domain.DeviceRef
		cursor string
	)
	for {
		resp, err := b.devices.ListBoundDevices(ctx, deviceport.ListBoundDevicesRequest{
			Page: deviceport.PageRequest{Cursor: cursor, Limit: pageLimit}})
		if err != nil {
			return nil, fmt.Errorf("runtime: привязанные устройства Device Identity: %w", err)
		}
		for _, d := range resp.Devices {
			out = append(out, domain.DeviceRef{DeviceID: d.DeviceID, TenantID: d.TenantID, SiteID: d.SiteID})
		}
		if resp.Page.NextCursor == "" {
			return out, nil
		}
		cursor = resp.Page.NextCursor
	}
}
