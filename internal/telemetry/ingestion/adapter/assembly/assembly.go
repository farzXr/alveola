// Package assembly — сборка потоков конвейера приёма, общая у монолита и
// сервиса telemetry-ingestion (R2.5.3): приёмник ClickHouse, подписчики
// смены привязки, публикация telemetry.validated и источник показаний.
// cmd/ решает, какой процесс её запускает; состав и порядок регистрации —
// один, иначе поведение до и после выделения различалось бы.
package assembly

import (
	"errors"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/redis/go-redis/v9"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	ingestionbus "alveola/internal/telemetry/ingestion/adapter/bus"
	ingestioncache "alveola/internal/telemetry/ingestion/adapter/cache"
	"alveola/internal/telemetry/ingestion/adapter/chsink"
	ingestionmqtt "alveola/internal/telemetry/ingestion/adapter/mqtt"
	"alveola/internal/telemetry/ingestion/adapter/rawkafka"
	"alveola/internal/telemetry/ingestion/app/pipeline"
	"alveola/internal/telemetry/ingestion/app/validate"
)

// Outbox — исходящая таблица конвейера (0030401_ingestion_outbox.sql).
const Outbox = outbox.Table("ingestion")

// KafkaPrincipal — принципал контекста в Kafka (deploy/staging/kafka-users.yaml):
// чтение telemetry.raw.v1 и device.binding.changed, запись
// telemetry.validated.v1.
const KafkaPrincipal = "telemetry-ingestion"

// Bus — шина процесса: подписки, исходящая таблица и очередь
// неразобранных для конвейера, который читает не из шины.
type Bus interface {
	msgbus.Subscriber
	Publisher(t outbox.Table) (msgbus.Publisher, error)
	DeadLetters() msgbus.DeadLetterSink
}

// Deps — зависимости потоков конвейера.
type Deps struct {
	Config    config.Config
	Pool      *pg.Pool
	Bus       Bus
	CH        driver.Conn
	Validator *validate.Validator
	// Shared — общий уровень кэша разрешения (Redis): его сбрасывает
	// подписчик группы.
	Shared *ingestioncache.Resolutions
	// Local — процессный уровень (nil — без него): его сбрасывает
	// широковещательная подписка, поэтому он только на шине Kafka.
	Local     *ingestioncache.Local
	Redis     redis.UniversalClient
	Clock     clock.Clock
	Telemetry *otel.Telemetry
	// ClientID — имя клиента Kafka процесса (alveola/<версия>,
	// telemetry-ingestion/<версия>).
	ClientID string
}

// ErrLocalNeedsKafka — процессный уровень без рассылки инвалидации каждой
// реплике принимал бы показания отвязанного устройства до 5 с.
var ErrLocalNeedsKafka = errors.New("ingestion: процессный кэш разрешения требует шины Kafka")

// Cache — кэш разрешения проверки: два уровня на шине Kafka (R2.5.3,
// G4-22), иначе только Redis.
func Cache(cfg config.Config, shared *ingestioncache.Resolutions) (validate.Cache, *ingestioncache.Local) {
	if cfg.Bus.Driver != "kafka" {
		return shared, nil
	}
	local := ingestioncache.NewLocal(ingestioncache.LocalTTL, ingestioncache.LocalMaxEntries)
	return ingestioncache.NewTiered(local, shared), local
}

// Streams регистрирует подписки и публикатор конвейера и возвращает
// потребителя входного потока. Показания читаются из telemetry.raw.v1
// (мост MQTT → Kafka, R2.2.5) либо, на внутрипроцессной шине, подписчиком
// MQTT; позиция в шине — смещение Kafka либо счётчик в Redis (R0.6.4).
func Streams(d Deps) (*ingestionbus.RawConsumer, error) {
	tel := d.Telemetry
	sink, err := chsink.New(d.CH, d.Clock, tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	if err := d.Bus.Subscribe(sink.Subscription()); err != nil {
		return nil, err
	}
	if err := d.Bus.Subscribe(ingestionbus.NewBindings(d.Shared).Subscription()); err != nil {
		return nil, err
	}
	if d.Local != nil {
		if d.Config.Bus.Driver != "kafka" {
			return nil, ErrLocalNeedsKafka
		}
		if err := d.Bus.Subscribe(ingestionbus.NewLocalBindings(d.Local).Subscription()); err != nil {
			return nil, err
		}
	}
	events, err := d.Bus.Publisher(Outbox)
	if err != nil {
		return nil, err
	}
	p, err := pipeline.New(ingestionmqtt.Decoder{}, d.Validator, d.Pool, events, d.Bus.DeadLetters(),
		ingestioncache.NewUnknownDevices(d.Redis, tel.Logger), tel.MeterProvider)
	if err != nil {
		return nil, err
	}
	if d.Config.Bus.Driver == "kafka" {
		return ingestionbus.NewRawConsumer(rawkafka.NewSource(func() (rawkafka.Reader, error) {
			opts, err := kafka.FromConfig(d.Config.Kafka, d.ClientID)
			if err != nil {
				return nil, err
			}
			return kafka.NewReader(opts, KafkaPrincipal, rawkafka.Topic, rawkafka.Group, false)
		}), p, ingestionbus.DefaultRetry, tel.Logger), nil
	}
	position, err := ingestioncache.NewPosition(d.Redis, tel.MeterProvider, tel.Logger)
	if err != nil {
		return nil, err
	}
	p.WithPosition(position)
	src, err := ingestionmqtt.NewSource(d.Config.MQTT, ingestionmqtt.Options{
		InstanceID: d.Config.App.InstanceID, Clock: d.Clock, Logger: tel.Logger,
	})
	if err != nil {
		return nil, err
	}
	return ingestionbus.NewRawConsumer(src, p, ingestionbus.DefaultRetry, tel.Logger), nil
}

// Validator — проверка принадлежности через порт Device Identity с кэшем
// разрешения: в монолите порт в процессе, в сервисе — gRPC-клиент.
func Validator(devices validate.Devices, cache validate.Cache, tel *otel.Telemetry) (*validate.Validator, error) {
	return validate.New(devices, validate.Options{Cache: cache, Logger: tel.Logger, MeterProvider: tel.MeterProvider})
}
