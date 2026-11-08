package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	devicecli "alveola/internal/device/identity/adapter/cli"
	provisioningassembly "alveola/internal/device/provisioning/adapter/assembly"
	firmwarecli "alveola/internal/device/provisioning/adapter/cli"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
)

// devicesOutbox — исходящая таблица модуля device/identity
// (0030201_devices_schema.sql).
const devicesOutbox = devicecli.Outbox

// errDevicesCLIRemote — модуль выделен в сервис devices (R2.5.5): у
// пользователя базы монолита нет прав на схему devices, подкоманды
// запускаются в поде сервиса (13-runbook.md, 4.55).
var errDevicesCLIRemote = errors.New("services.devices задан: модуль выделен в сервис devices — " +
	"запустите подкоманду в его поде (/service device …, /service firmware …)")

// deviceCmd — служебные операции над реестром устройств (devicecli.Run):
// организации — модуль tenant в процессе (исходящая таблица
// tenants.outbox), повтор отзывов — step-ca из provisioning.ca_*.
func deviceCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return devicecli.Run(ctx, devicecli.Deps{Prog: "alveola"}, nil, stdout)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if devicesRemote(cfg) {
		return errDevicesCLIRemote
	}
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer cleanup()
	clk := clock.System{}
	tenants, err := newTenantOutboxService(pool, clk)
	if err != nil {
		return err
	}
	d := devicecli.Deps{Pool: pool, Config: cfg, Clock: clk, Tenants: tenants, Prog: "alveola"}
	revoker, err := provisioningassembly.Replayer(pool, cfg.Provisioning, clk)
	if err != nil {
		return fmt.Errorf("device: %w", err)
	}
	if revoker != nil { // nil-указатель в интерфейсе не был бы nil
		d.Revoker = revoker
	}
	return devicecli.Run(ctx, d, args, stdout)
}

// firmwareCmd — обновление прошивки по воздуху (firmwarecli.Run).
func firmwareCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return firmwarecli.Run(ctx, config.Config{}, "alveola", nil, stdout)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if devicesRemote(cfg) {
		return errDevicesCLIRemote
	}
	return firmwarecli.Run(ctx, cfg, "alveola", args, stdout)
}
