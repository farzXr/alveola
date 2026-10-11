package bus

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/msgbus"
)

// CompromisedConsumer — имя потребителя device.certificate.revoked модуля
// в шине.
const CompromisedConsumer = "device.compromised"

// Blocker — блокировка скомпрометированного устройства
// (internal/device/identity/app/binding.Manager).
type Blocker interface {
	Block(ctx context.Context, tenantID, deviceID uuid.UUID, at time.Time) (bool, error)
}

// Compromised — подписчик device.certificate.revoked (R1.6.2; T-18c):
// отзыв с причиной COMPROMISED переводит устройство в BLOCKED и снимает
// его с организации. Остальные причины (LOST, DECOMMISSIONED) устройство
// не блокируют: оно остаётся в организации и после нового выпуска
// сертификата снова на связи.
type Compromised struct {
	blocker Blocker
}

// NewCompromised возвращает подписчика.
func NewCompromised(b Blocker) *Compromised { return &Compromised{blocker: b} }

// Subscription — подписка для регистрации в шине до её запуска.
func (c *Compromised) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: provisioningport.TopicDeviceCertificateRevoked, Consumer: CompromisedConsumer,
		Handler: c.Handle}
}

// reasonCompromised — RevocationReason COMPROMISED (строкой тела события).
const reasonCompromised = "COMPROMISED"

// errCompromisedTenant — организация тела не совпадает с организацией
// конверта: дефект производителя.
var errCompromisedTenant = errors.New("device: организация события отзыва не совпадает с конвертом")

// Handle блокирует устройство при причине COMPROMISED. Повтор безопасен:
// заблокированное устройство Block не меняет.
func (c *Compromised) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[provisioningport.DeviceCertificateRevoked](e)
	if err != nil {
		return err
	}
	if ev.TenantID == uuid.Nil || ev.TenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errCompromisedTenant)
	}
	if ev.Reason != reasonCompromised {
		return nil
	}
	_, err = c.blocker.Block(ctx, ev.TenantID, ev.DeviceID, ev.RevokedAt.Time)
	return err
}
