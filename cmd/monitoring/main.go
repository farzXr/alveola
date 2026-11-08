// Команда monitoring — выделенный сервис Monitoring & Rules (R2.5.4) по
// шаблону cmd/<service> (R2.5.1): контракт
// alveola.monitoringrules.v1.MonitoringRulesService на grpc.addr (правила,
// тревоги, подтверждение, удаление данных организации), оценка
// telemetry.validated и device.status.changed, проекция площадок по
// device.binding.changed, напоминания в очереди схемы rules и публикация
// alerts.events, rules.changed и usage.threshold.reached через rules.outbox.
// Предел правил — Tenant по gRPC, принадлежность устройства — Device
// Identity по gRPC. Сборка — wire.go, порядок запуска и остановки —
// internal/platform/svc.
//
// Подкоманды:
//
//	monitoring [serve]    запустить сервис (по умолчанию)
//	monitoring version    напечатать версию сборки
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

	"alveola/internal/platform/config"
)

// version подставляется при сборке: -ldflags "-X main.version=<версия>"
// (Dockerfile.service): у сервиса своя версия, тег monitoring/vX.Y.Z.
var version = "dev"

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
