// Команда devices — выделенный сервис Device Identity и Device
// Provisioning (R2.5.5) по шаблону cmd/<service> (R2.5.1): контракты
// alveola.deviceidentity.v1.DeviceRegistryService и
// DeviceProvisioningService на grpc.addr (реестр, привязка по коду,
// перечень и карточка, привязанные устройства для засева обхода Device
// Runtime, отзыв сертификата), точка входа устройств на provisioning.addr
// (выпуск, ротация, обновление прошивки), авторизационный hook брокера и
// список отзыва сертификатов на http.ops_addr, подписки модулей
// (device.compromised, device.command.changed, tenant.status.changed,
// device.binding.changed для отзыва) и публикация devices.outbox.
// Статус организации, предел устройств и площадка — Tenant по gRPC.
// Сборка — wire.go, порядок запуска и остановки — internal/platform/svc.
//
// Подкоманды:
//
//	devices [serve]    запустить сервис (по умолчанию)
//	devices version    напечатать версию сборки
//	devices device …   служебные операции над реестром (как alveola device)
//	devices firmware … обновление прошивки (как alveola firmware)
//	devices outbox-publisher  публикатор отношений devices.outbox (R2.5.6):
//	                   отдельный Deployment образа сервиса со своей учётной
//	                   записью и ключом Permify
//
// device и firmware при выделенном модуле запускаются в поде сервиса
// (kubectl exec, бинарный файл /service): у монолита прав на схему devices
// нет (13-runbook.md, 4.55).
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	identityassembly "alveola/internal/device/identity/adapter/assembly"
	devicecli "alveola/internal/device/identity/adapter/cli"
	provisioningassembly "alveola/internal/device/provisioning/adapter/assembly"
	firmwarecli "alveola/internal/device/provisioning/adapter/cli"
	"alveola/internal/platform/authz/permify/relpub"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
)

// version подставляется при сборке: -ldflags "-X main.version=<версия>"
// (Dockerfile.service): у сервиса своя версия, тег devices/vX.Y.Z.
var version = "dev"

// prog — имя программы в справке подкоманд: в образе это /service.
const prog = "devices"

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("остановка с ошибкой", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		return serve(ctx)
	case "version":
		_, err := fmt.Fprintln(stdout, version)
		return err
	case "device":
		return deviceCmd(ctx, args[1:], stdout)
	case "firmware":
		return firmwareCmd(ctx, args[1:], stdout)
	case "outbox-publisher":
		if len(args) != 1 {
			return fmt.Errorf("outbox-publisher: лишние аргументы %q", args[1:])
		}
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		return relpub.Run(ctx, cfg, identityassembly.RelationPublisher, version)
	default:
		return fmt.Errorf("неизвестная подкоманда %q", cmd)
	}
}

func serve(ctx context.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	app, cleanup, err := InitializeApp(ctx, cfg)
	if err != nil {
		return err
	}
	defer cleanup()
	return app.Run(ctx)
}

// deviceCmd — служебные операции над реестром (devicecli.Run): организации
// — Tenant по gRPC (services.tenant), повтор отзывов — step-ca.
func deviceCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return devicecli.Run(ctx, devicecli.Deps{Prog: prog}, nil, stdout)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	tenants, closeTenants, err := newTenants(cfg)
	if err != nil {
		return err
	}
	defer closeTenants()
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer cleanup()
	clk := clock.System{}
	d := devicecli.Deps{Pool: pool, Config: cfg, Clock: clk, Tenants: tenants, Prog: prog}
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
		return firmwarecli.Run(ctx, config.Config{}, prog, nil, stdout)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	return firmwarecli.Run(ctx, cfg, prog, args, stdout)
}
