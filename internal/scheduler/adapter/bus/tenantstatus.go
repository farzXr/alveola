// Package bus — входящие события модуля scheduler.
package bus

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
	tenantport "alveola/internal/tenant/port"
)

// RetentionConsumer — имя потребителя tenant.status.changed в шине.
const RetentionConsumer = "scheduler.retention"

// RetentionApplier — приведение срока хранения к тарифу
// (app/retention.Service).
type RetentionApplier interface {
	Apply(ctx context.Context, tenantID uuid.UUID) error
}

// TenantStatus — подписчик tenant.status.changed: смена статуса
// организации — единственное событие Tenant Management, которое несёт
// тариф (поле plan), поэтому по нему планировщик сверяет срок хранения
// показаний (решение Р-7).
//
// В 06-data-contracts.md, раздел 3, планировщика среди потребителей
// tenant.status.changed нет, а отдельного события смены тарифа нет вовсе
// (смена тарифа — R3, биллинг). Расхождение передано в R0.10.6.
type TenantStatus struct {
	retention RetentionApplier
}

// NewTenantStatus возвращает подписчика.
func NewTenantStatus(r RetentionApplier) *TenantStatus { return &TenantStatus{retention: r} }

// Subscription — подписка для регистрации в шине до её запуска.
func (c *TenantStatus) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: tenantport.TopicTenantStatusChanged, Consumer: RetentionConsumer, Handler: c.Handle}
}

var errTenantMismatch = errors.New("организация в теле события не совпадает с заголовком tenant_id")

// Handle сверяет срок хранения показаний организации события. Отказ
// портов — временный: шина повторит доставку.
func (c *TenantStatus) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[tenantport.TenantStatusChanged](e)
	if err != nil {
		return err
	}
	if ev.TenantID != e.TenantID || ev.TenantID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	return c.retention.Apply(ctx, ev.TenantID)
}
