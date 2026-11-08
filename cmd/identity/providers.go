package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"alveola/internal/gateway/adapter/httpin"
	identityassembly "alveola/internal/identity/adapter/assembly"
	identitybus "alveola/internal/identity/adapter/bus"
	identitygrpc "alveola/internal/identity/adapter/grpcin"
	"alveola/internal/identity/adapter/idp"
	"alveola/internal/identity/app/recovery"
	"alveola/internal/identity/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/flags"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/kafka"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/svc"
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
)

// Значения, без которых сервис работал бы молча неверно или не ответил бы
// ни на один вызов: на внутрипроцессной шине он не узнал бы ни об одном
// новом или исключённом участнике, без Tenant не проверил бы тариф при
// федерации.
var (
	errNoKafka  = errors.New("bus.driver: сервису нужна шина Kafka: события участников приходят из неё")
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

// newPool — свой пул под пользователем alveola_identity (R2.5.6): права —
// схема profiles, журнал своих доставок, очередь неразобранных (И-7).
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

// newCipher — шифрование тел очереди неразобранных ключом платформы.
func newCipher(cfg config.Config) (*crypto.Cipher, error) { return crypto.FromConfig(cfg.Crypto) }

// newDeadLetters — строка очереди неразобранных рядом с топиком *.dlq.v1
// (R2.2.4); служебная роль И-7.
func newDeadLetters(pool *pg.Pool, cipher *crypto.Cipher, clk clock.Clock) (*msgbus.FailedMessages, error) {
	return msgbus.NewFailedMessages(pool, cipher, clk, nil)
}

// newBus — шина Kafka принципалом контекста: только подписки, своей
// исходящей таблицы у модуля нет.
func newBus(cfg config.Config, pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages, logger *slog.Logger) (*kafka.Bus, error) {
	if cfg.Bus.Driver != "kafka" {
		return nil, errNoKafka
	}
	opts, err := kafka.FromConfig(cfg.Kafka, "identity/"+version)
	if err != nil {
		return nil, err
	}
	opts.ConsumerPrincipal = func(string) (string, bool) { return identityassembly.KafkaPrincipal, true }
	opts.DeadLetters = dlq
	opts.Logger = logger
	return kafka.New(pool, clk, opts)
}

// newTenants — Tenant по gRPC: тариф организации для федерации. В
// готовность не входит: отказ соседа не снимает реплику с балансировки.
func newTenants(cfg config.Config) (*tenantgrpc.Client, func(), error) {
	if cfg.Services.Tenant == "" {
		return nil, nil, errNoTenant
	}
	return tenantgrpc.Dial(cfg.Services.Tenant, cfg.GRPC)
}

// newFlags — признаки функциональности по организации (flagd через
// OpenFeature, R1.8.3); без flags.ofrep_url все признаки выключены.
func newFlags(ctx context.Context, cfg config.Config) (flags.Flags, error) {
	return flags.New(ctx, cfg.Flags)
}

// newKeycloak — административный API управляемой области.
func newKeycloak(cfg config.Config) (*idp.KeycloakAdmin, error) {
	return identityassembly.Keycloak(cfg)
}

// loginURL — вход веб-клиента Gateway: куда Keycloak возвращает
// пользователя после подтверждения адреса и смены пароля.
func loginURL(cfg config.Config) string {
	return strings.TrimSuffix(cfg.HTTP.PublicBaseURL, "/") + httpin.BaseURL + "/auth/login"
}

// newRecovery — очередь писем восстановления доступа.
func newRecovery(cfg config.Config, kc *idp.KeycloakAdmin, logger *slog.Logger) *recovery.Service {
	return identityassembly.Recovery(cfg, kc, loginURL(cfg), logger)
}

// newIdentity — порт модуля (identityassembly.Identity).
func newIdentity(cfg config.Config, pool *pg.Pool, keys *crypto.TenantKeys, rec *recovery.Service, kc *idp.KeycloakAdmin,
	tenants *tenantgrpc.Client, features flags.Flags, clk clock.Clock, logger *slog.Logger) port.Identity {
	return identityassembly.Identity(cfg, pool, keys, rec, kc, tenants, features, clk, logger)
}

// newMembers — подписка tenant.member.changed (identityassembly.Members).
func newMembers(cfg config.Config, pool *pg.Pool, kc *idp.KeycloakAdmin, bus *kafka.Bus, clk clock.Clock,
	logger *slog.Logger) (*identitybus.Members, error) {
	return identityassembly.Members(cfg, pool, kc, bus, loginURL(cfg), clk, logger)
}

// newWorkers — шина и очередь восстановления доступа. Подписка
// зарегистрирована к этому моменту (newMembers).
func newWorkers(_ *identitybus.Members, bus *kafka.Bus, rec *recovery.Service) []svc.Worker {
	return []svc.Worker{bus, rec}
}

// newGRPCServer — контракт модуля для Gateway и планировщика. Сверка
// профиля при входе, восстановление доступа и проверка федеративного входа
// — без x-tenant-id (identitygrpc.SystemMethods).
func newGRPCServer(cfg config.Config, identity port.Identity, logger *slog.Logger) (*grpcx.Server, error) {
	if cfg.GRPC.Addr == "" {
		return nil, errNoGRPC
	}
	s := grpcx.NewServer(cfg.GRPC, logger, grpcx.WithoutTenant(identitygrpc.SystemMethods...))
	identitygrpc.New(identity).Register(s.Registrar())
	return s, nil
}
