package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/redis/go-redis/v9"

	notificationcache "alveola/internal/notification/adapter/cache"
	notificationgrpc "alveola/internal/notification/adapter/grpcin"
	notificationpush "alveola/internal/notification/adapter/push"
	notificationrepo "alveola/internal/notification/adapter/repo"
	notificationapp "alveola/internal/notification/app"
	notificationchannels "alveola/internal/notification/app/channels"
	notificationdeliverylog "alveola/internal/notification/app/deliverylog"
	notificationpreferences "alveola/internal/notification/app/preferences"
	notificationport "alveola/internal/notification/port"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
	"alveola/internal/platform/redisx"
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
)

var errNoTenant = errors.New("services.tenant: обязательное значение: адрес модуля Tenant")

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

// newPool — свой пул сервиса под своим пользователем базы (pg.dsn и
// pg.max_conns сервиса, R2.5.1): права — только на схему notifications.
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

// newRedis — коды подтверждения и ограничитель попыток.
func newRedis(cfg config.Config, health *httpx.Health) (redis.UniversalClient, func()) {
	c := redisx.New(cfg.Redis)
	health.AddCheck("redis", func(ctx context.Context) error { return c.Ping(ctx).Err() })
	return c, func() { _ = c.Close() } //nolint:errcheck // закрытие при остановке процесса
}

// newTenants — Tenant по gRPC. В проверку готовности не входит:
// недоступность соседа не снимает реплику с балансировки, иначе отказ
// одного сервиса каскадом выводил бы остальные.
func newTenants(cfg config.Config) (*tenantgrpc.Client, func(), error) {
	if cfg.Services.Tenant == "" {
		return nil, nil, errNoTenant
	}
	return tenantgrpc.Dial(cfg.Services.Tenant, cfg.GRPC)
}

// newChannels — контактные каналы (набор зависимостей тот же, что в
// монолите).
func newChannels(cfg config.Config, pool *pg.Pool, keys *crypto.TenantKeys, rdb redis.UniversalClient,
	limiter *ratelimit.Limiter, tenants *tenantgrpc.Client, push *notificationpush.Providers,
	clk clock.Clock) (*notificationchannels.Manager, error) {
	mac, err := crypto.MACFromConfig(cfg.Crypto)
	if err != nil {
		return nil, err
	}
	return notificationchannels.New(notificationchannels.Deps{
		Pool: pool, Repo: notificationrepo.NewChannels(), Keys: keys, MAC: mac,
		Codes: notificationcache.NewCodes(rdb), Attempts: limiter, Members: tenants, Providers: push.ChannelProviders(),
		Clock: clk, Preferences: notificationrepo.NewPreferences(), Policies: notificationrepo.NewPolicies(),
	}), nil
}

func newPreferences(pool *pg.Pool, clk clock.Clock) *notificationpreferences.Service {
	return notificationpreferences.New(pool, notificationrepo.NewPreferences(), notificationrepo.NewChannels(), clk)
}

func newPort(pool *pg.Pool, ch *notificationchannels.Manager, prefs *notificationpreferences.Service) notificationport.Notifications {
	return notificationapp.New(ch, notificationdeliverylog.New(pool, notificationrepo.New()), prefs)
}

// newGRPCServer — контракт сервиса. Слушатель обязателен: сервис без него
// ничего не делает.
func newGRPCServer(cfg config.Config, notifications notificationport.Notifications, logger *slog.Logger) (*grpcx.Server, error) {
	if cfg.GRPC.Addr == "" {
		return nil, errors.New("grpc.addr: обязательное значение")
	}
	s := grpcx.NewServer(cfg.GRPC, logger)
	notificationgrpc.New(notifications).Register(s.Registrar())
	return s, nil
}
