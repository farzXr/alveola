// Команда telemetry-aggregation — выделенный сервис Telemetry Aggregation (R2.5.3) по шаблону
// cmd/<service> (R2.5.1): контракт
// alveola.aggregation.v1.TelemetryAggregationService на grpc.addr поверх
// ClickHouse; срок хранения тарифа, перечень устройств и открытые тревоги
// — gRPC-клиентами Tenant, Device Identity и Monitoring & Rules. Зонды и
// метрики — на http.ops_addr. Сборка — wire.go, порядок запуска и
// остановки — internal/platform/svc.
//
// Подкоманды:
//
//	telemetry-aggregation [serve]    запустить сервис (по умолчанию)
//	telemetry-aggregation version    напечатать версию сборки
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
// (Dockerfile.service): у сервиса своя версия, тег telemetry-aggregation/vX.Y.Z.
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
	// PostgreSQL сервису агрегации не нужен: показания — в ClickHouse,
	// остальное — у владельцев по gRPC.
	cfg, err := config.LoadWithout("pg")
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
