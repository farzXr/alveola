package bus

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/msgbus"
)

// RevocationsConsumer — имя потребителя device.certificate.revoked модуля
// в шине.
const RevocationsConsumer = "runtime.revocations"

// RevocationHandler — обработка отзыва сертификата (liveness.Tracker).
type RevocationHandler interface {
	OnCertificateRevoked(ctx context.Context, id, tenantID uuid.UUID, at time.Time) error
}

// Revocations — подписчик device.certificate.revoked (R1.6.2): отзыв
// сертификата привязанного устройства по запросу организации переводит
// его в OFFLINE с причиной CERTIFICATE_REVOKED (06-data-contracts.md,
// раздел 3.6a).
type Revocations struct {
	tracker RevocationHandler
}

// NewRevocations возвращает подписчика.
func NewRevocations(t RevocationHandler) *Revocations { return &Revocations{tracker: t} }

// Subscription — подписка для регистрации в шине до её запуска.
func (r *Revocations) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: provisioningport.TopicDeviceCertificateRevoked, Consumer: RevocationsConsumer,
		Handler: r.Handle}
}

// errRevocationTenant — организация тела не совпадает с организацией
// конверта: дефект производителя.
var errRevocationTenant = errors.New("runtime: организация события отзыва не совпадает с конвертом")

// Handle разбирает событие и передаёт отзыв обработчику. Момент — момент
// отзыва (revoked_at), а не доставки.
func (r *Revocations) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[provisioningport.DeviceCertificateRevoked](e)
	if err != nil {
		return err
	}
	if ev.TenantID == uuid.Nil || ev.TenantID != e.TenantID {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errRevocationTenant)
	}
	return r.tracker.OnCertificateRevoked(ctx, ev.DeviceID, ev.TenantID, ev.RevokedAt.Time)
}
