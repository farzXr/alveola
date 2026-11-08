// Package assembly — сборка модуля Device Runtime, общая у монолита и
// сервиса device-runtime (R2.5.4): хранилище состояний связи в Redis,
// команды устройствам, подписчики признаков живости и подтверждений,
// обход индекса присутствия с координатором шардов, подписки на привязки
// и отзывы сертификатов, публикация через runtime.outbox. cmd/ решает,
// какой процесс её запускает; состав и порядок регистрации — один.
package assembly

import (
	"context"
	"log/slog"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/errgroup"

	deviceport "alveola/internal/device/identity/port"
	runtimebroker "alveola/internal/device/runtime/adapter/broker"
	runtimebus "alveola/internal/device/runtime/adapter/bus"
	runtimecache "alveola/internal/device/runtime/adapter/cache"
	"alveola/internal/device/runtime/adapter/heartbeats"
	runtimemqtt "alveola/internal/device/runtime/adapter/mqtt"
	"alveola/internal/device/runtime/adapter/registry"
	runtimerepo "alveola/internal/device/runtime/adapter/repo"
	runtimeapp "alveola/internal/device/runtime/app"
	"alveola/internal/device/runtime/app/commands"
	"alveola/internal/device/runtime/app/liveness"
	"alveola/internal/device/runtime/app/status"
	"alveola/internal/device/runtime/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
)

// Outbox — исходящая таблица модуля (0050501_runtime_outbox.sql).
const Outbox = outbox.Table("runtime")

// KafkaPrincipal — принципал контекста в Kafka (deploy/staging/kafka-users.yaml):
// чтение device.heartbeat, device.binding.changed и
// device.certificate.revoked, запись device.status.changed и
// device.command.changed; группы с префиксом runtime.
const KafkaPrincipal = "device-runtime"

// Bus — шина процесса: подписки и публикатор исходящей таблицы.
type Bus interface {
	msgbus.Subscriber
	Publisher(t outbox.Table) (msgbus.Publisher, error)
}

// Store — хранилище состояний связи и индекс обхода в Redis (R0.5.5).
func Store(rdb redis.UniversalClient) *runtimecache.RedisStatusStore { return runtimecache.New(rdb) }

// Commands — команды устройствам (R1.2.3): runtime.device_commands,
// события device.command.changed в runtime.outbox, доставка через HTTP API
// брокера (provisioning.broker_api_*; без него команды принимаются и
// ждут), отметки недоставленных — в Redis. Принадлежность устройства —
// порт Device Identity (в монолите в процессе, в сервисе — gRPC).
func Commands(cfg config.Config, pool *pg.Pool, bus Bus, store *runtimecache.RedisStatusStore,
	rdb redis.UniversalClient, devices commands.Devices, clk clock.Clock, logger *slog.Logger) (*commands.Service, error) {
	events, err := bus.Publisher(Outbox)
	if err != nil {
		return nil, err
	}
	d := commands.Deps{Pool: pool, Repo: runtimerepo.Commands{}, Events: events, Marks: runtimecache.NewCommandMarks(rdb),
		Locator: store, Devices: devices, Clock: clk, Logger: logger}
	if p := cfg.Provisioning; p.BrokerAPIURL != "" {
		broker, err := runtimebroker.New(runtimebroker.Config{URL: p.BrokerAPIURL, Key: p.BrokerAPIKey, Secret: p.BrokerAPISecret.Reveal()})
		if err != nil {
			return nil, err
		}
		d.Broker = broker
	} else {
		logger.Warn("команды устройствам не доставляются: provisioning.broker_api_url не задан")
	}
	return commands.New(d), nil
}

// Port — порт модуля: состояние связи (R0.5.5) и команды (R1.2.3).
func Port(store *runtimecache.RedisStatusStore, cmds *commands.Service) port.DeviceRuntime {
	return runtimeapp.New(status.New(store), cmds)
}

// Loops — фоновые циклы модуля: подписчик признаков живости, подписчик
// подтверждений команд и обход индекса присутствия. Подписки на
// device.binding.changed и device.certificate.revoked — у шины.
type Loops struct {
	// Heartbeats — подписчик признаков живости: MQTT в процессе либо топик
	// device.heartbeat.v1 моста при bus.driver=kafka (R2.2.5).
	Heartbeats interface{ Run(context.Context) error }
	// Acks — подписчик подтверждений команд (R1.2.3).
	Acks    *runtimemqtt.AckSubscriber
	Sweeper *liveness.Sweeper
	// Tracker — сигналы состояния связи: вебхук присутствия брокера
	// (R1.2.5) на служебном слушателе процесса модуля.
	Tracker *liveness.Tracker
}

// Run выполняет циклы до отмены ctx. nil — модуль не в этом процессе
// (выделенный сервис): Run сразу возвращается.
func (r *Loops) Run(ctx context.Context) error {
	if r == nil {
		return nil
	}
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return r.Heartbeats.Run(gctx) })
	g.Go(func() error { return r.Acks.Run(gctx) })
	g.Go(func() error { return r.Sweeper.Run(gctx) })
	return g.Wait()
}

// Deps — зависимости циклов модуля.
type Deps struct {
	Config   config.Config
	Pool     *pg.Pool
	Bus      Bus
	Redis    redis.UniversalClient
	Store    *runtimecache.RedisStatusStore
	Commands *commands.Service
	// Bound — привязанные устройства для засева индекса обхода: порт
	// Device Identity (R2.5.5; в процессе — модуль, в сервисе — клиент
	// gRPC).
	Bound     deviceport.BoundDevices
	Clock     clock.Clock
	Telemetry *otel.Telemetry
	// ClientID — имя клиента Kafka процесса (alveola/<версия>,
	// device-runtime/<версия>).
	ClientID string
}

// NewLoops собирает циклы (R0.5.5): индекс присутствия в Redis, обход раз
// в 5 с с засевом из реестра через порт Device Identity (R2.5.5), device.status.changed через
// runtime.outbox, подписки на привязки и отзывы сертификатов (R1.6.2) до
// запуска шины, гистограмма задержки обнаружения потери связи (R1.7.3).
//
// Обход делят реплики (R2.5.4, G4-15): координатор узла
// app.instance_id распределяет 16 шардов по составу участников в Redis, а
// хранилище отклоняет обход с устаревшим ограждающим номером.
func NewLoops(d Deps) (*Loops, error) {
	logger := d.Telemetry.Logger
	events, err := d.Bus.Publisher(Outbox)
	if err != nil {
		return nil, err
	}
	producer := runtimebus.NewStatusChangeProducer(d.Pool, events)
	tracker := liveness.NewTracker(d.Store, producer, d.Clock, logger)
	// Команды устройствам (R1.2.3): доставка по признаку живости и при
	// возврате на связь.
	tracker.SetCommands(d.Commands)
	if err := d.Bus.Subscribe(runtimebus.NewBindings(tracker).Subscription()); err != nil {
		return nil, err
	}
	// Отзыв сертификата без отвязки (R1.6.2): OFFLINE с причиной
	// CERTIFICATE_REVOKED.
	if err := d.Bus.Subscribe(runtimebus.NewRevocations(tracker).Subscription()); err != nil {
		return nil, err
	}
	hb, err := newHeartbeats(d, tracker, logger)
	if err != nil {
		return nil, err
	}
	acks, err := runtimemqtt.NewAcks(d.Config.MQTT, d.Commands, runtimemqtt.Options{
		InstanceID: d.Config.App.InstanceID, Clock: d.Clock, Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	coord := liveness.NewCoordinator(runtimecache.NewLease(d.Redis), d.Config.App.InstanceID, d.Clock, logger)
	if err := coord.WithMetrics(d.Telemetry.MeterProvider); err != nil {
		return nil, err
	}
	sweeper, err := liveness.NewSweeper(d.Store, producer, registry.New(d.Bound), d.Clock, logger).
		WithCoordinator(coord).WithMetrics(d.Telemetry.MeterProvider)
	if err != nil {
		return nil, err
	}
	sweeper.OnSeed(d.Commands.RestoreMarks)
	return &Loops{Heartbeats: hb, Acks: acks, Sweeper: sweeper, Tracker: tracker}, nil
}

// newHeartbeats — подписчик признаков живости по bus.driver: подписчик MQTT
// в процессе либо топик моста (R2.2.5).
func newHeartbeats(d Deps, tracker *liveness.Tracker, logger *slog.Logger) (interface{ Run(context.Context) error }, error) {
	if d.Config.Bus.Driver == "kafka" {
		return heartbeats.New(func() (heartbeats.Reader, error) {
			opts, err := kafka.FromConfig(d.Config.Kafka, d.ClientID)
			if err != nil {
				return nil, err
			}
			return kafka.NewReader(opts, KafkaPrincipal, heartbeats.Topic, heartbeats.Group, true)
		}, tracker, d.Clock, logger), nil
	}
	return runtimemqtt.New(d.Config.MQTT, tracker, runtimemqtt.Options{
		InstanceID: d.Config.App.InstanceID, Clock: d.Clock, Logger: logger,
	})
}
