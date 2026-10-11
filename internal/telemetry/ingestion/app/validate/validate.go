// Package validate — проверка принадлежности устройства организации в
// конвейере приёма (C4 L4 10b/03-device-validator.puml).
//
// Объём R0.3.4 — один вызов порта Device Identity на сообщение. Кэш
// разрешения в Redis с версией привязки (10b/04, 13a раздел 11.5),
// инвалидация по device.binding.changed (10b/05), пакетное разрешение и
// размыкатель — R0.6.3: на тестовом контуре в несколько устройств вызов
// на каждое сообщение — это единицы запросов в секунду к собственной базе,
// а кэш без инвалидации по событию означал бы приём показаний отвязанного
// устройства до истечения срока записи, то есть был бы хуже, чем его
// отсутствие.
package validate

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/msgbus"
)

// Resolution — результат проверки (10b/03, Resolution).
type Resolution struct {
	Valid             bool
	TenantID          uuid.UUID
	SiteID            uuid.UUID // uuid.Nil — нераспределено
	Room              string    // пусто — не задано
	RetentionDays     int32
	BindingGeneration int64
	// Failure — класс отказа общего перечня (06, раздел 3.8).
	Failure  msgbus.FailureClass
	CacheTTL time.Duration
}

// Validator проверяет устройство через порт Device Identity.
type Validator struct {
	devices deviceport.DeviceRegistry
}

// New возвращает проверку поверх порта devices.
func New(devices deviceport.DeviceRegistry) *Validator {
	return &Validator{devices: devices}
}

// Validate разрешает устройство deviceID в организацию. Ошибка —
// недоступность реестра (apperr.Unavailable): сообщение не отклоняется, а
// обрабатывается повторно (06, раздел 3.8: DOWNSTREAM_UNAVAILABLE — не
// DLQ).
func (v *Validator) Validate(ctx context.Context, deviceID uuid.UUID) (Resolution, error) {
	r, err := v.devices.ResolveDevice(ctx, deviceport.ResolveDeviceRequest{DeviceID: deviceID})
	if err != nil {
		if apperr.Is(err, apperr.Invalid) {
			return Resolution{}, err
		}
		return Resolution{}, apperr.Wrap(apperr.Unavailable, fmt.Errorf("ingestion: реестр устройств: %w", err))
	}
	return Resolution{
		Valid:             r.Valid,
		TenantID:          r.TenantID,
		SiteID:            r.SiteID,
		Room:              r.Room,
		RetentionDays:     r.RetentionDays,
		BindingGeneration: r.BindingGeneration,
		// Значения перечня совпадают по контракту
		// (alveola.common.v1.FailureClass без префикса).
		Failure:  msgbus.FailureClass(r.Failure),
		CacheTTL: time.Duration(r.CacheTTLSeconds) * time.Second,
	}, nil
}
