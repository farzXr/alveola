package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	devicegrpc "alveola/internal/device/identity/adapter/grpcclient"
	monitoringgrpc "alveola/internal/monitoring/adapter/grpcclient"
	"alveola/internal/platform/ch"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/svc"
	aggregationassembly "alveola/internal/telemetry/aggregation/adapter/assembly"
	aggregationgrpc "alveola/internal/telemetry/aggregation/adapter/grpcin"
	"alveola/internal/telemetry/aggregation/port"
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
)

// Адреса модулей, без которых сервис не ответил бы ни на один вызов.
var (
	errNoTenant     = errors.New("services.tenant: обязательное значение: адрес модуля Tenant")
	errNoDevices    = errors.New("services.devices: обязательное значение: адрес Device Identity")
	errNoMonitoring = errors.New("services.monitoring: обязательное значение: адрес Monitoring & Rules")
	errNoGRPC       = errors.New("grpc.addr: обязательное значение")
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

// newClickHouse — база телеметрии. Входит в готовность: без неё сервис не
// отвечает ни на один вызов, и реплику незачем держать в балансировке.
func newClickHouse(ctx context.Context, cfg config.Config, health *httpx.Health) (driver.Conn, func(), error) {
	conn, cleanup, err := ch.New(ctx, cfg.CH)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("clickhouse", conn.Ping)
	return conn, cleanup, nil
}

// newTenants, newDevices, newMonitoring — модули монолита по gRPC. В
// готовность не входят: отказ соседа не снимает реплику с балансировки.
func newTenants(cfg config.Config) (*tenantgrpc.Client, func(), error) {
	if cfg.Services.Tenant == "" {
		return nil, nil, errNoTenant
	}
	return tenantgrpc.Dial(cfg.Services.Tenant, cfg.GRPC)
}

func newDevices(cfg config.Config) (*devicegrpc.Client, func(), error) {
	if cfg.Services.Devices == "" {
		return nil, nil, errNoDevices
	}
	return devicegrpc.Dial(cfg.Services.Devices, cfg.GRPC)
}

func newMonitoring(cfg config.Config) (*monitoringgrpc.Client, func(), error) {
	if cfg.Services.Monitoring == "" {
		return nil, nil, errNoMonitoring
	}
	return monitoringgrpc.Dial(cfg.Services.Monitoring, cfg.GRPC)
}

// newPort — модуль, тот же, что у монолита.
func newPort(conn driver.Conn, tenants *tenantgrpc.Client, devices *devicegrpc.Client,
	alerts *monitoringgrpc.Client, clk clock.Clock) port.TelemetryAggregation {
	return aggregationassembly.New(conn, tenants, devices, alerts, clk)
}

// newGRPCServer — контракт сервиса. Слушатель обязателен: сервис без него
// ничего не делает.
func newGRPCServer(cfg config.Config, agg port.TelemetryAggregation, logger *slog.Logger) (*grpcx.Server, error) {
	if cfg.GRPC.Addr == "" {
		return nil, errNoGRPC
	}
	s := grpcx.NewServer(cfg.GRPC, logger)
	aggregationgrpc.New(agg).Register(s.Registrar())
	return s, nil
}

// newWorkers — фоновых компонентов нет: сервис только отвечает на вызовы.
func newWorkers() []svc.Worker { return nil }
