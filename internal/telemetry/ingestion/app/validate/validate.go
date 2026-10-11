// Package validate — проверка принадлежности устройства организации в
// конвейере приёма (C4 L4 10b/03-device-validator.puml) с кэшем
// разрешения (10b/04, 13a раздел 11.5): на каждое сообщение — чтение
// кэша, при промахе — вызов порта Device Identity и запись результата с
// номером привязки. Одна проверка обслуживает и конвейер, и
// авторизационный hook брокера (R0.6.1): hook прогревает кэш, конвейер
// попадает в него.
package validate

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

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
	Failure msgbus.FailureClass
	// CacheTTL — срок, на который владелец данных разрешил кэшировать
	// результат (ResolveDeviceResponse.cache_ttl_seconds). У результата
	// из кэша не заполняется.
	CacheTTL time.Duration
}

// Cache — кэш разрешения (10b/04; порт объявлен в потребителе,
// реализация — adapter/cache). Запись с номером привязки меньше
// сохранённого кэш отвергает сам: проверка и запись атомарны на стороне
// хранилища.
type Cache interface {
	// Get возвращает разрешение устройства; false — промах.
	Get(ctx context.Context, id uuid.UUID) (Resolution, bool, error)
	// Put записывает разрешение; false — отвергнуто (в кэше более
	// поздний номер привязки).
	Put(ctx context.Context, id uuid.UUID, res Resolution) (bool, error)
}

// Options — необязательные зависимости проверки.
type Options struct {
	// Cache — кэш разрешения; nil — вызов реестра на каждое сообщение.
	Cache  Cache
	Logger *slog.Logger
	// MeterProvider — метрика попаданий кэша (07-slo-catalog.md, раздел
	// 10: коэффициент попаданий ≥ 99 %).
	MeterProvider metric.MeterProvider
}

// Validator проверяет устройство через порт Device Identity.
type Validator struct {
	devices deviceport.DeviceRegistry
	cache   Cache
	logger  *slog.Logger
	lookups metric.Int64Counter
}

// New возвращает проверку поверх порта devices.
func New(devices deviceport.DeviceRegistry, opts Options) (*Validator, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.MeterProvider == nil {
		opts.MeterProvider = otelapi.GetMeterProvider()
	}
	lookups, err := opts.MeterProvider.Meter("alveola/internal/telemetry/ingestion").Int64Counter(
		"alveola_ingestion_resolve_cache",
		metric.WithDescription("Разрешение устройства: hit — из кэша, miss — вызов реестра, error — кэш недоступен"))
	if err != nil {
		return nil, err
	}
	return &Validator{devices: devices, cache: opts.Cache, logger: opts.Logger, lookups: lookups}, nil
}

// Результаты обращения к кэшу — значения метки result.
const (
	lookupHit   = "hit"
	lookupMiss  = "miss"
	lookupError = "error"
)

// Validate разрешает устройство deviceID в организацию. Ошибка —
// недоступность реестра (apperr.Unavailable): сообщение не отклоняется, а
// обрабатывается повторно (06, раздел 3.8: DOWNSTREAM_UNAVAILABLE — не
// DLQ). Недоступность кэша ошибкой не является: проверка идёт в реестр
// (13a, раздел 11.5: «деградация: рост задержки, прямые вызовы»).
func (v *Validator) Validate(ctx context.Context, deviceID uuid.UUID) (Resolution, error) {
	outcome := lookupMiss
	if v.cache != nil {
		res, ok, err := v.cache.Get(ctx, deviceID)
		switch {
		case err != nil:
			outcome = lookupError
			v.logger.WarnContext(ctx, "приём телеметрии: кэш разрешения недоступен, запрос в реестр",
				"device_id", deviceID, "err", err)
		case ok:
			v.lookups.Add(ctx, 1, metric.WithAttributes(attribute.String("result", lookupHit)))
			return res, nil
		}
	}
	v.lookups.Add(ctx, 1, metric.WithAttributes(attribute.String("result", outcome)))

	r, err := v.devices.ResolveDevice(ctx, deviceport.ResolveDeviceRequest{DeviceID: deviceID})
	if err != nil {
		if apperr.Is(err, apperr.Invalid) {
			return Resolution{}, err
		}
		return Resolution{}, apperr.Wrap(apperr.Unavailable, fmt.Errorf("ingestion: реестр устройств: %w", err))
	}
	res := Resolution{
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
	}
	if v.cache != nil && outcome == lookupMiss {
		// Отвергнутая запись (false) — штатно: результат прочитан до
		// смены привязки, и следующее сообщение перечитает реестр.
		if _, err := v.cache.Put(ctx, deviceID, res); err != nil {
			v.logger.WarnContext(ctx, "приём телеметрии: запись в кэш разрешения", "device_id", deviceID, "err", err)
		}
	}
	return res, nil
}
