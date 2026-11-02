// Команда notification — выделенный сервис Notifications (R2.5.1, R2.5.2),
// первый по шаблону cmd/<service>: один модуль, контракт gRPC на grpc.addr,
// подписки на Kafka и очередь доставки, зонды и метрики на http.ops_addr,
// зависимости от других модулей — их gRPC-клиентами вместо портов в
// процессе. Сборка — wire.go, порядок запуска и остановки —
// internal/platform/svc.
//
// Подкоманды:
//
//	notification [serve]    запустить сервис (по умолчанию)
//	notification version    напечатать версию сборки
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
// (Dockerfile.service): у сервиса своя версия, тег notification/vX.Y.Z.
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
