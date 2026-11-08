package main

import (
	"alveola/internal/device/provisioning/adapter/assembly"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/ratelimit"
)

// DeviceServer — точка входа устройств device.<домен> (provisioning.addr,
// assembly.DeviceServer); нулевое значение — точка входа не в этом
// процессе.
type DeviceServer = assembly.DeviceServer

// Provisioning — модуль device/provisioning (assembly.Provisioning):
// нулевое значение — модуль не в этом процессе (выключен или выделен в
// сервис devices, R2.5.5).
type Provisioning = assembly.Provisioning

// newProvisioning — модуль device/provisioning в процессе (assembly.New).
// При выделенном Device Identity (services.devices) модуль работает в
// том же сервисе devices: выпуск, отзыв, список отзыва и hook брокера —
// там.
func newProvisioning(cfg config.Config, pool *pg.Pool, bus EventBus, clk clock.Clock,
	tel *otel.Telemetry) (Provisioning, error) {
	if devicesRemote(cfg) {
		return Provisioning{}, nil
	}
	return assembly.New(cfg, pool, bus, clk, tel)
}

// newDeviceServer — точка входа устройств (assembly.NewDeviceServer);
// при выделенном модуле — у сервиса devices.
func newDeviceServer(cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter,
	limiter *ratelimit.Limiter, provisioning Provisioning) (DeviceServer, error) {
	if devicesRemote(cfg) {
		return DeviceServer{}, nil
	}
	return assembly.NewDeviceServer(cfg, tel, pw, limiter, provisioning)
}
