// Package bus — входящие события модуля device/identity:
// tenant.status.changed (копия статуса организации у устройств) и
// device.certificate.revoked (блокировка скомпрометированного устройства,
// R1.6.2).
package bus

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"alveola/internal/device/identity/domain"
	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

// TenantStatusConsumer — имя потребителя tenant.status.changed в шине.
const TenantStatusConsumer = "device.tenant-status"

// StatusUpdater — обновление копии статуса
// (internal/device/identity/app/tenantstatus.Service).
type StatusUpdater interface {
	UpdateTenantStatus(ctx context.Context, tenantID uuid.UUID, status domain.TenantStatus) (int64, error)
}

// TenantStatus — подписчик tenant.status.changed.
type TenantStatus struct {
	updater StatusUpdater
}

// NewTenantStatus возвращает подписчика.
func NewTenantStatus(u StatusUpdater) *TenantStatus { return &TenantStatus{updater: u} }

// Subscription — подписка для регистрации в шине до её запуска.
func (c *TenantStatus) Subscription() msgbus.Subscription {
	return msgbus.Subscription{
		Topic:    tenantport.TopicTenantStatusChanged,
		Consumer: TenantStatusConsumer,
		Handler:  c.Handle,
	}
}

var errTenantMismatch = errors.New("организация в теле события не совпадает с заголовком tenant_id")

// Handle обновляет копию статуса у устройств организации. Порядок событий
// одной организации сохраняет ключ партиционирования (tenant_id): поздняя
// смена не перекроется ранней.
func (c *TenantStatus) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[tenantport.TenantStatusChanged](e)
	if err != nil {
		return err
	}
	if ev.TenantID != e.TenantID || ev.TenantID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	_, err = c.updater.UpdateTenantStatus(ctx, ev.TenantID, domain.TenantStatus(ev.Status))
	return err
}
