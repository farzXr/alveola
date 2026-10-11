package bus

import (
	"context"

	"github.com/google/uuid"

	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/platform/msgbus"
)

// CommandsConsumer — имя потребителя device.command.changed в шине.
const CommandsConsumer = "device.commands"

// IntervalUpdater — запрошенный и подтверждённый интервал
// (internal/device/identity/app/interval.Service).
type IntervalUpdater interface {
	Apply(ctx context.Context, tenantID, deviceID uuid.UUID, requested, reported *int32) error
}

// Commands — подписчик device.command.changed (R1.2.3): команда смены
// интервала принята — запрошенное значение карточки; применена
// устройством — подтверждённое. Отказ, истечение и замена значений не
// меняют: запрошенное остаётся тем, что хотел пользователь, а
// подтверждённое — тем, что устройство применило в последний раз, и
// интерфейс видит расхождение (US-309).
type Commands struct {
	updater IntervalUpdater
}

// NewCommands возвращает подписчика.
func NewCommands(u IntervalUpdater) *Commands { return &Commands{updater: u} }

// Subscription — подписка для регистрации в шине до её запуска.
func (c *Commands) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: runtimeport.TopicDeviceCommandChanged, Consumer: CommandsConsumer, Handler: c.Handle}
}

// Handle — порядок событий одного устройства сохраняет ключ
// «организация + устройство»: позднее значение не перекроется ранним.
// Повтор безопасен — значение то же.
func (c *Commands) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[runtimeport.DeviceCommandChanged](e)
	if err != nil {
		return err
	}
	if ev.TenantID != e.TenantID || ev.TenantID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, errTenantMismatch)
	}
	if ev.Kind != runtimeport.CommandSetTelemetryInterval || ev.TelemetryIntervalSec == 0 {
		return nil
	}
	v := ev.TelemetryIntervalSec
	switch ev.State {
	case runtimeport.CommandAccepted:
		return c.updater.Apply(ctx, ev.TenantID, ev.DeviceID, &v, nil)
	case runtimeport.CommandApplied:
		return c.updater.Apply(ctx, ev.TenantID, ev.DeviceID, nil, &v)
	case runtimeport.CommandPublished, runtimeport.CommandFailed, runtimeport.CommandExpired:
	}
	return nil
}
