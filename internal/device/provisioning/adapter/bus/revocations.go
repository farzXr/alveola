// Package bus — подписки модуля device/provisioning во внутренней шине.
package bus

import (
	"context"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/device/provisioning/port"
	"alveola/internal/platform/msgbus"
)

// RevocationsConsumer — имя потребителя device.binding.changed модуля в
// шине.
const RevocationsConsumer = "provisioning.revocations"

// Revocations — подписчик device.binding.changed: отвязка и
// принудительная перепривязка отзывают сертификаты устройства (FR-17a;
// C4 L4 10f/08, outboxForRevocationRule).
//
// Почему через событие, а не вызовом из транзакции отвязки. Отзыв — это
// сетевые вызовы центра и брокера, а транзакция через границу модулей
// невыразима (06-data-contracts.md, раздел 4.3: реестр сертификатов
// пишет только модуль выпуска). Событие записывается в devices.outbox в
// одной транзакции с отвязкой и с признаком certificate_revoked = true, а
// шина доставляет его этому подписчику «хотя бы раз» и повторяет с
// отсрочкой, пока отзыв не завершится: отказ процесса между фиксацией
// отвязки и отзывом не оставит устройство подключённым по действующему
// сертификату — именно этот дефект исправлен в 10f/08. Отзыв идемпотентен
// (pki.Revoker), поэтому повтор безопасен.
type Revocations struct {
	provisioning port.DeviceProvisioning
}

// NewRevocations возвращает подписчика.
func NewRevocations(p port.DeviceProvisioning) *Revocations {
	return &Revocations{provisioning: p}
}

// Subscription — подписка для регистрации в шине до её запуска.
func (r *Revocations) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: deviceport.TopicDeviceBindingChanged, Consumer: RevocationsConsumer, Handler: r.Handle}
}

// Handle отзывает все действующие сертификаты устройства, если смена
// привязки их отзывает (certificate_revoked): отвязка — с причиной
// UNBOUND, принудительная перепривязка (R1.4.5) — REBOUND. Остальные виды
// смены (привязка, смена площадки) сертификат не затрагивают. Ошибка
// возвращается шине — событие будет доставлено повторно.
func (r *Revocations) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[deviceport.DeviceBindingChanged](e)
	if err != nil {
		return err
	}
	if !ev.CertificateRevoked {
		return nil
	}
	var reason string
	switch ev.ChangeKind {
	case deviceport.BindingUnbound:
		reason = "UNBOUND"
	case deviceport.BindingForceRebound:
		reason = "REBOUND"
	case deviceport.BindingUnknown, deviceport.BindingBound, deviceport.BindingSiteAssigned,
		deviceport.BindingSiteDetached, deviceport.BindingSiteChanged:
		return nil
	default:
		return nil
	}
	_, err = r.provisioning.RevokeCertificate(ctx, port.RevokeCertificateRequest{DeviceID: ev.DeviceID, Reason: reason})
	return err
}
