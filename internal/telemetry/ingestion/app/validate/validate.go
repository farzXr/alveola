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

// BatchCache — кэш, читающий записи нескольких устройств за одно
// обращение (Prefetch). Необязателен: без него Prefetch читает по одной.
type BatchCache interface {
	// GetMany возвращает найденные разрешения; отсутствующих в карте нет.
	GetMany(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Resolution, error)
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

// Devices — используемая часть порта Device Identity: в монолите —
// прикладной сервис, в выделенном сервисе — gRPC-клиент (R2.5.3).
type Devices interface {
	ResolveDevice(ctx context.Context, req deviceport.ResolveDeviceRequest) (deviceport.ResolveDeviceResponse, error)
	ResolveDevices(ctx context.Context, req deviceport.ResolveDevicesRequest) (deviceport.ResolveDevicesResponse, error)
}

// Validator проверяет устройство через порт Device Identity.
type Validator struct {
	devices Devices
	cache   Cache
	logger  *slog.Logger
	lookups metric.Int64Counter
}

// New возвращает проверку поверх порта devices.
func New(devices Devices, opts Options) (*Validator, error) {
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
		return Resolution{}, registryError(err)
	}
	res := resolution(r)
	if v.cache != nil && outcome == lookupMiss {
		v.put(ctx, deviceID, res)
	}
	return res, nil
}

// Prefetch разрешает устройства выборки источника заранее (R2.5.3,
// G2-5): промахи кэша — одним вызовом ResolveDevices на каждые
// MaxResolveDevices устройств вместо вызова на сообщение, результаты — в
// кэш, откуда их берёт Validate. Без кэша ничего не делает: сохранить
// результат негде. Ошибки не возвращаются, а пишутся в журнал: Validate
// сообщения повторит разрешение и отработает отказ по своим правилам
// (недоступность реестра — повтор сообщения, а не отказ выборки).
func (v *Validator) Prefetch(ctx context.Context, ids []uuid.UUID) {
	if v.cache == nil || len(ids) < 2 {
		return
	}
	misses := v.misses(ctx, ids)
	for len(misses) > 0 {
		chunk := misses[:min(len(misses), deviceport.MaxResolveDevices)]
		misses = misses[len(chunk):]
		req := deviceport.ResolveDevicesRequest{Devices: make([]deviceport.ResolveDeviceRequest, 0, len(chunk))}
		for _, id := range chunk {
			req.Devices = append(req.Devices, deviceport.ResolveDeviceRequest{DeviceID: id})
		}
		resp, err := v.devices.ResolveDevices(ctx, req)
		if err != nil {
			v.logger.WarnContext(ctx, "приём телеметрии: пакетное разрешение устройств, разрешение по одному",
				"devices", len(chunk), "err", err)
			return
		}
		if len(resp.Results) != len(chunk) {
			v.logger.WarnContext(ctx, "приём телеметрии: пакетное разрешение устройств, ответ не того размера",
				"devices", len(chunk), "results", len(resp.Results))
			return
		}
		v.lookups.Add(ctx, int64(len(chunk)), metric.WithAttributes(attribute.String("result", lookupMiss)))
		for i, r := range resp.Results {
			v.put(ctx, chunk[i], resolution(r))
		}
	}
}

// misses — устройства ids без записи в кэше, без повторов, в порядке
// первого появления. Недоступный кэш — промах всех: Prefetch тогда лишь
// снимает с реестра повторные вызовы по одному.
func (v *Validator) misses(ctx context.Context, ids []uuid.UUID) []uuid.UUID {
	uniq := make([]uuid.UUID, 0, len(ids))
	seen := make(map[uuid.UUID]bool, len(ids))
	for _, id := range ids {
		if id != uuid.Nil && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	found := map[uuid.UUID]Resolution{}
	if bc, ok := v.cache.(BatchCache); ok {
		var err error
		if found, err = bc.GetMany(ctx, uniq); err != nil {
			v.logger.WarnContext(ctx, "приём телеметрии: кэш разрешения недоступен", "err", err)
			found = map[uuid.UUID]Resolution{}
		}
	} else {
		for _, id := range uniq {
			if res, ok, err := v.cache.Get(ctx, id); err == nil && ok {
				found[id] = res
			}
		}
	}
	out := uniq[:0]
	for _, id := range uniq {
		if _, ok := found[id]; !ok {
			out = append(out, id)
		}
	}
	return out
}

// put — запись в кэш. Отвергнутая запись (false) — штатно: результат
// прочитан до смены привязки, и следующее сообщение перечитает реестр.
func (v *Validator) put(ctx context.Context, id uuid.UUID, res Resolution) {
	if _, err := v.cache.Put(ctx, id, res); err != nil {
		v.logger.WarnContext(ctx, "приём телеметрии: запись в кэш разрешения", "device_id", id, "err", err)
	}
}

func registryError(err error) error {
	if apperr.Is(err, apperr.Invalid) {
		return err
	}
	return apperr.Wrap(apperr.Unavailable, fmt.Errorf("ingestion: реестр устройств: %w", err))
}

func resolution(r deviceport.ResolveDeviceResponse) Resolution {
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
	}
}
