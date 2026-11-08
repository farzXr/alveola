package bus

import (
	"context"
	"errors"

	"github.com/google/uuid"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/platform/msgbus"
	"alveola/internal/tenant/app/deviceusage"
)

// DevicesConsumer — имя потребителя device.binding.changed (журнал
// доставки, группа Kafka, очередь неразобранных
// device.binding.changed.dlq.v1).
const DevicesConsumer = "tenant.device-usage"

// DeviceProjection — проекция устройств (deviceusage.Projection).
type DeviceProjection interface {
	Apply(ctx context.Context, tenantID uuid.UUID, c deviceusage.Change) error
}

var errNoDevice = errors.New("device.binding.changed без устройства")

// Devices — подписчик device.binding.changed (R2.5.5).
type Devices struct {
	projection DeviceProjection
}

// NewDevices возвращает подписчика.
func NewDevices(p DeviceProjection) *Devices { return &Devices{projection: p} }

// Subscription — подписка для регистрации в шине до её запуска.
func (d *Devices) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: deviceport.TopicDeviceBindingChanged, Consumer: DevicesConsumer, Handler: d.Handle}
}

// Handle применяет событие: организация до смены, если она другая, теряет
// устройство; организация после смены получает его с текущей площадкой.
func (d *Devices) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[deviceport.DeviceBindingChanged](e)
	if err != nil {
		return err
	}
	if ev.DeviceID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errNoDevice)
	}
	base := deviceusage.Change{DeviceID: ev.DeviceID, Generation: ev.BindingGeneration, ChangedAt: ev.ChangedAt.Time}
	if prev := ev.PreviousTenantID; prev != nil && *prev != uuid.Nil &&
		(ev.CurrentTenantID == nil || *ev.CurrentTenantID != *prev) {
		if err := d.projection.Apply(ctx, *prev, base); err != nil {
			return err
		}
	}
	if cur := ev.CurrentTenantID; cur != nil && *cur != uuid.Nil {
		c := base
		c.Bound = true
		if ev.CurrentSiteID != nil {
			c.SiteID = *ev.CurrentSiteID
		}
		return d.projection.Apply(ctx, *cur, c)
	}
	return nil
}
