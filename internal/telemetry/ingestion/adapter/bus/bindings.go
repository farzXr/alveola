package bus

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/platform/msgbus"
)

// BindingsConsumer — имя потребителя device.binding.changed модуля в
// шине (06-data-contracts.md, раздел 3: потребитель — Telemetry
// Ingestion, инвалидация кэша).
const BindingsConsumer = "ingestion.bindings"

// Invalidator — сброс записи кэша разрешения с номером привязки из
// события (adapter/cache.Resolutions).
type Invalidator interface {
	Invalidate(ctx context.Context, id uuid.UUID, generation int64) (bool, error)
}

// Bindings — подписчик device.binding.changed (C4 L4
// 10b/05-binding-change-consumer.puml): каждое событие сбрасывает запись
// кэша разрешения устройства и оставляет маркер с номером привязки, ниже
// которого результаты разрешения в кэш больше не принимаются.
//
// Инвалидация — при ЛЮБОМ виде смены, без ветвления (10b/05,
// BindingChangeKind): смена организации и смена площадки одинаково
// делают запись устаревшей, а вид, добавленный позже, обязан
// инвалидировать, а не молча пропускаться.
//
// На R0–R1 событие доставляется одному обработчику на кластер (шина
// поверх outbox и river), а не каждой реплике (10b/05, GroupPolicy):
// достаточно, потому что кэш один — в Redis, процессного уровня нет
// (adapter/cache.Resolutions).
type Bindings struct {
	cache Invalidator
}

// NewBindings возвращает подписчика.
func NewBindings(c Invalidator) *Bindings { return &Bindings{cache: c} }

// Subscription — подписка для регистрации в шине до её запуска.
func (b *Bindings) Subscription() msgbus.Subscription {
	return msgbus.Subscription{Topic: deviceport.TopicDeviceBindingChanged, Consumer: BindingsConsumer, Handler: b.Handle}
}

// Handle сбрасывает запись устройства. Отказ Redis — временный: шина
// повторит доставку, а до неё запись ограничена сроком (60 с) и номером
// привязки (повтор идемпотентен: маркер с тем же номером).
func (b *Bindings) Handle(ctx context.Context, e msgbus.Event) error {
	ev, err := msgbus.Decode[deviceport.DeviceBindingChanged](e)
	if err != nil {
		return err
	}
	if ev.DeviceID == uuid.Nil {
		return msgbus.Defect(msgbus.FailureSchemaInvalid, fmt.Errorf("device.binding.changed без device_id"))
	}
	if _, err := b.cache.Invalidate(ctx, ev.DeviceID, ev.BindingGeneration); err != nil {
		return err
	}
	return nil
}
