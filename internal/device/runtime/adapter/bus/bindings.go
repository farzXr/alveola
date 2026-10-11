package bus

import (
	"context"

	"github.com/google/uuid"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/device/runtime/app/liveness"
	"alveola/internal/platform/msgbus"
)

// BindingsConsumer — имя потребителя device.binding.changed модуля в шине.
const BindingsConsumer = "runtime.bindings"

// BindingHandler — обработка смены привязки (liveness.Tracker).
type BindingHandler interface {
	OnBindingChanged(ctx context.Context, c liveness.BindingChange) error
}

// Bindings — подписчик device.binding.changed: смена привязки ставит
// устройство на наблюдение либо снимает с него (06-data-contracts.md,
// раздел 3, таблица топиков: потребитель — Device Runtime).
type Bindings struct {
	tracker BindingHandler
}

// NewBindings возвращает подписчика.
func NewBindings(t BindingHandler) *Bindings { return &Bindings{tracker: t} }

// Subscription — подписка для регистрации в шине до её запуска.
func (b *Bindings) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: deviceport.TopicDeviceBindingChanged, Consumer: BindingsConsumer, Handler: b.Handle}
}

// Handle разбирает событие. Неизвестный вид смены (от более новой схемы)
// не обрабатывается. Порядок событий одного устройства сохраняет ключ
// партиционирования device_id.
func (b *Bindings) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[deviceport.DeviceBindingChanged](e)
	if err != nil {
		return err
	}
	c := liveness.BindingChange{DeviceID: ev.DeviceID, ChangedAt: ev.ChangedAt.Time}
	switch ev.ChangeKind {
	case deviceport.BindingBound, deviceport.BindingForceRebound, deviceport.BindingSiteAssigned,
		deviceport.BindingSiteDetached, deviceport.BindingSiteChanged:
		if ev.CurrentTenantID == nil {
			return nil
		}
		c.TenantID = *ev.CurrentTenantID
		if ev.CurrentSiteID != nil {
			c.SiteID = *ev.CurrentSiteID
		}
		// Принудительная перепривязка (R1.4.5): прежней организации
		// устройство больше не принадлежит — для неё это отвязка.
		if ev.ChangeKind == deviceport.BindingForceRebound && ev.PreviousTenantID != nil {
			c.PreviousTenantID = *ev.PreviousTenantID
			if ev.PreviousSiteID != nil {
				c.PreviousSiteID = *ev.PreviousSiteID
			}
		}
	case deviceport.BindingUnbound:
		c.TenantID = uuid.Nil
		if ev.PreviousTenantID != nil {
			c.PreviousTenantID = *ev.PreviousTenantID
		}
		if ev.PreviousSiteID != nil {
			c.PreviousSiteID = *ev.PreviousSiteID
		}
	case deviceport.BindingUnknown:
		return nil
	default:
		return nil
	}
	return b.tracker.OnBindingChanged(ctx, c)
}
