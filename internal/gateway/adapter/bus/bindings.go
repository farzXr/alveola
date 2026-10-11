package bus

import (
	"context"

	"github.com/google/uuid"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/msgbus"
)

// BindingsConsumer — имя потребителя device.binding.changed Gateway.
const BindingsConsumer = "gateway.bindings"

// Bindings — подписчик device.binding.changed: сброс кэша положительных
// решений по устройству (10a/07, invalidateResourceRule; R1.3.3). Смена
// привязки и площадки меняет принадлежность РЕСУРСА, а не роли субъекта:
// сброс по субъекту её не покрывает, и до истечения срока решения
// носители роли прежней организации или площадки получали бы
// «разрешено» по устройству, которое им больше не доступно.
type Bindings struct {
	decisions Decisions
}

// NewBindings возвращает подписчика.
func NewBindings(decisions Decisions) *Bindings { return &Bindings{decisions: decisions} }

// Subscription — подписка для регистрации в шине до её запуска.
func (b *Bindings) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: deviceport.TopicDeviceBindingChanged, Consumer: BindingsConsumer, Handler: b.Handle}
}

// Handle сбрасывает решения по устройству в прежней и новой организации
// (ключ решения включает организацию). Любой вид смены — и
// неизвестный из более новой схемы — сбрасывает: лишний сброс стоит
// одного обращения к движку, пропущенный — окна доступа.
func (b *Bindings) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[deviceport.DeviceBindingChanged](e)
	if err != nil {
		return err
	}
	device := authz.Device(ev.DeviceID)
	for _, tenant := range []*uuid.UUID{ev.PreviousTenantID, ev.CurrentTenantID} {
		if tenant == nil {
			continue
		}
		if err := b.decisions.InvalidateResource(ctx, *tenant, device); err != nil {
			return err
		}
	}
	return nil
}
