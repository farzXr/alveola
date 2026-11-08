package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/redis/go-redis/v9"

	identityassembly "alveola/internal/device/identity/adapter/assembly"
	devicegrpc "alveola/internal/device/identity/adapter/grpcin"
	deviceapp "alveola/internal/device/identity/app"
	"alveola/internal/device/identity/app/binding"
	"alveola/internal/device/identity/app/bound"
	devicediagnostics "alveola/internal/device/identity/app/diagnostics"
	provisioningassembly "alveola/internal/device/provisioning/adapter/assembly"
	"alveola/internal/device/provisioning/adapter/crl"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/redisx"
	"alveola/internal/platform/svc"
	ingestionassembly "alveola/internal/telemetry/ingestion/adapter/assembly"
	"alveola/internal/telemetry/ingestion/adapter/brokerauthz"
	ingestioncache "alveola/internal/telemetry/ingestion/adapter/cache"
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
)

// Значения, без которых сервис работал бы молча неверно или не ответил бы
// ни на один вызов: на внутрипроцессной шине его события привязки не
// получил бы никто, без Tenant не прошла бы ни одна привязка.
var (
	errNoKafka  = errors.New("bus.driver: сервису нужна шина Kafka: события привязки и подписки модулей идут через неё")
	errNoTenant = errors.New("services.tenant: обязательное значение: адрес модуля Tenant")
	errNoGRPC   = errors.New("grpc.addr: обязательное значение")
)

func newTelemetry(ctx context.Context, cfg config.Config) (*otel.Telemetry, func(), error) {
	tel, cleanup, err := otel.New(ctx, cfg, otel.WithServiceVersion(version))
	if err != nil {
		return nil, nil, err
	}
	tel.SetGlobal()
	return tel, cleanup, nil
}

func newLogger(tel *otel.Telemetry) *slog.Logger { return tel.Logger }

func newClock() clock.Clock { return clock.System{} }

// newProblemWriter — ответы об ошибках точки входа устройств в формате
// RFC 9457, как у монолита.
func newProblemWriter(logger *slog.Logger) httpx.ProblemWriter { return problem.New(logger) }

// newPool — свой пул под пользователем alveola_devices (R2.5.5): права —
// схема devices, журнал своих доставок и служебные роли модулей (И-1, И-2,
// И-4, И-7, И-8, И-10, И-11, И-23).
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

// newRedis — ограничитель частоты привязки и первичного выпуска (R0.5.3)
// и кэш разрешения устройства hook брокера (R0.6.3). Входит в готовность.
func newRedis(cfg config.Config, health *httpx.Health) (redis.UniversalClient, func()) {
	c := redisx.New(cfg.Redis)
	health.AddCheck("redis", func(ctx context.Context) error { return c.Ping(ctx).Err() })
	return c, func() { _ = c.Close() } //nolint:errcheck // закрытие при остановке процесса
}

// newTenants — модуль Tenant по gRPC: статус организации, предел
// устройств и площадка для привязки, организация для поиска по серийному
// номеру. В готовность не входит.
func newTenants(cfg config.Config) (*tenantgrpc.Client, func(), error) {
	if cfg.Services.Tenant == "" {
		return nil, nil, errNoTenant
	}
	return tenantgrpc.Dial(cfg.Services.Tenant, cfg.GRPC)
}

// newCipher — шифрование тел очереди неразобранных ключом платформы.
func newCipher(cfg config.Config) (*crypto.Cipher, error) { return crypto.FromConfig(cfg.Crypto) }

// newDeadLetters — очередь неразобранных: запись отказов подписок (И-7) и
// классы отказов устройства для консоли поддержки (И-11).
func newDeadLetters(pool *pg.Pool, cipher *crypto.Cipher, clk clock.Clock) (*msgbus.FailedMessages, error) {
	return msgbus.NewFailedMessages(pool, cipher, clk, nil)
}

// consumerPrincipal — принципал подписки по префиксу имени потребителя
// (deploy/staging/kafka-users.yaml): отзыв сертификатов по
// device.binding.changed — Device Provisioning, остальное — Device
// Identity.
func consumerPrincipal(consumer string) (string, bool) {
	switch {
	case strings.HasPrefix(consumer, "provisioning."):
		return identityassembly.ProvisioningPrincipal, true
	case strings.HasPrefix(consumer, "device."):
		return identityassembly.KafkaPrincipal, true
	}
	return "", false
}

// newBus — шина Kafka принципалами контекстов: подписки модулей и
// публикатор devices.outbox под ролью своей таблицы (И-23), а не общей
// И-3.
func newBus(cfg config.Config, pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages, logger *slog.Logger) (*kafka.Bus, error) {
	if cfg.Bus.Driver != "kafka" {
		return nil, errNoKafka
	}
	opts, err := kafka.FromConfig(cfg.Kafka, "devices/"+version)
	if err != nil {
		return nil, err
	}
	opts.TablePrincipals = map[outbox.Table]string{identityassembly.Outbox: identityassembly.KafkaPrincipal}
	opts.ConsumerPrincipal = consumerPrincipal
	opts.Outbox.Role = pg.RoleDevicesPublisher
	opts.DeadLetters = dlq
	opts.Logger = logger
	return kafka.New(pool, clk, opts)
}

// newLimiter — общий ограничитель частоты на Redis (R0.5.3).
func newLimiter(rdb redis.UniversalClient, clk clock.Clock) *ratelimit.Limiter {
	return ratelimit.New(rdb, clk)
}

// newBinding — привязка по коду (identityassembly.Binding).
func newBinding(cfg config.Config, pool *pg.Pool, bus *kafka.Bus, tenants *tenantgrpc.Client, limiter *ratelimit.Limiter,
	clk clock.Clock, logger *slog.Logger) (*binding.Manager, error) {
	return identityassembly.Binding(cfg, pool, bus, tenants, limiter, clk, logger)
}

// newProvisioning — модуль device/provisioning (provisioningassembly.New);
// без provisioning.addr — выключен.
func newProvisioning(cfg config.Config, pool *pg.Pool, bus *kafka.Bus, clk clock.Clock,
	tel *otel.Telemetry) (provisioningassembly.Provisioning, error) {
	return provisioningassembly.New(cfg, pool, bus, clk, tel)
}

// newDevices — порт реестра целиком (identityassembly.Devices): сертификат
// для поиска по серийному номеру — из модуля выпуска этого же процесса.
func newDevices(pool *pg.Pool, bus *kafka.Bus, b *binding.Manager, tenants *tenantgrpc.Client,
	prov provisioningassembly.Provisioning, dlq *msgbus.FailedMessages, clk clock.Clock) (*deviceapp.Service, error) {
	if _, err := identityassembly.Registry(pool, bus); err != nil {
		return nil, err
	}
	var certs devicediagnostics.Certificates
	if prov.Port != nil {
		certs = prov.Port
	}
	return identityassembly.Devices(pool, b, tenants, certs, dlq, clk), nil
}

// Subscriptions — подписки Device Identity помимо привязки:
// device.command.changed и tenant.status.changed. Регистрируются до
// запуска шины.
type Subscriptions struct{}

// newSubscriptions регистрирует подписки модуля.
func newSubscriptions(pool *pg.Pool, bus *kafka.Bus) (Subscriptions, error) {
	if _, err := identityassembly.Commands(pool, bus); err != nil {
		return Subscriptions{}, err
	}
	if _, err := identityassembly.TenantStatus(pool, bus); err != nil {
		return Subscriptions{}, err
	}
	return Subscriptions{}, nil
}

// BrokerHook — авторизационный hook брокера (R0.6.1) с проверкой
// сертификата сессии (R1.1.6): проверка устройства — реестром этого
// процесса, кэш разрешения — общий с конвейером приёма в Redis (R0.6.3;
// сбрасывает его сервис telemetry-ingestion).
type BrokerHook struct{ http.Handler }

// newBrokerHook собирает hook.
func newBrokerHook(devices *deviceapp.Service, rdb redis.UniversalClient, prov provisioningassembly.Provisioning,
	tel *otel.Telemetry) (BrokerHook, error) {
	v, err := ingestionassembly.Validator(devices, ingestioncache.NewResolutions(rdb), tel)
	if err != nil {
		return BrokerHook{}, err
	}
	h, err := brokerauthz.New(v, tel.MeterProvider, tel.Logger)
	if err != nil {
		return BrokerHook{}, err
	}
	return BrokerHook{prov.Hook(h, tel.Logger)}, nil
}

// newDeviceServer — точка входа устройств (provisioningassembly.NewDeviceServer).
func newDeviceServer(cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter, limiter *ratelimit.Limiter,
	prov provisioningassembly.Provisioning) (provisioningassembly.DeviceServer, error) {
	return provisioningassembly.NewDeviceServer(cfg, tel, pw, limiter, prov)
}

// deviceServer — точка входа устройств как задача процесса.
type deviceServer struct {
	provisioningassembly.DeviceServer
}

func (d deviceServer) Run(ctx context.Context) error { return d.Serve(ctx) }

// newWorkers — шина, циклы модуля выпуска (список отзыва, задания) и
// точка входа устройств. Подписки зарегистрированы к этому моменту.
func newWorkers(bus *kafka.Bus, _ Subscriptions, prov provisioningassembly.Provisioning,
	ds provisioningassembly.DeviceServer) []svc.Worker {
	return []svc.Worker{bus, prov, deviceServer{ds}}
}

// newOps — служебный слушатель с hook брокера и списком отзыва (R1.1.5):
// их вызывает EMQX пространства имён devices (deploy/staging/emqx.yaml).
func newOps(cfg config.Config, tel *otel.Telemetry, health *httpx.Health, hook BrokerHook,
	prov provisioningassembly.Provisioning) *httpx.Server {
	routes := []svc.Route{{Pattern: "POST " + brokerauthz.Path, Handler: hook}}
	if prov.CRL != nil {
		routes = append(routes, svc.Route{Pattern: "GET " + crl.Path, Handler: prov.CRL})
	}
	return svc.NewOpsWith(cfg, tel, health, routes)
}

// noRevoker — модуль выпуска выключен (provisioning.addr пуст): отзывать
// нечем, как у Gateway монолита без модуля (503).
type noRevoker struct{}

var errNoProvisioning = errors.New("devices: модуль выпуска сертификатов устройств не подключён")

func (noRevoker) RevokeCertificate(context.Context,
	provisioningport.RevokeCertificateRequest) (provisioningport.RevokeCertificateResponse, error) {
	return provisioningport.RevokeCertificateResponse{}, apperr.Wrap(apperr.Unavailable, errNoProvisioning)
}

// newGRPCServer — контракты модулей для монолита и сервисов: реестр (с
// системными вызовами без x-tenant-id) и выпуск.
func newGRPCServer(cfg config.Config, devices *deviceapp.Service, b *bound.Service,
	prov provisioningassembly.Provisioning, logger *slog.Logger) (*grpcx.Server, error) {
	if cfg.GRPC.Addr == "" {
		return nil, errNoGRPC
	}
	var revoker devicegrpc.Revoker = noRevoker{}
	if prov.Port != nil {
		revoker = prov.Port
	}
	s := grpcx.NewServer(cfg.GRPC, logger, grpcx.WithoutTenant(devicegrpc.SystemMethods...))
	devicegrpc.New(devices, b).Register(s.Registrar())
	devicegrpc.NewProvisioning(revoker, devices).Register(s.Registrar())
	return s, nil
}
