// Команда gateway — выделенный Gateway (BFF, R2.5.6) по шаблону
// cmd/<service> (R2.5.1): клиентский API и BFF с веб-клиентом на
// http.addr, консоль поддержки на http.support_addr, сессии входа в Redis,
// решения о доступе — только Permify (authz.engine=permify) с кэшем
// положительных решений в Redis. Порты модулей — gRPC-клиенты их
// сервисов; своей схемы домена у Gateway нет: в базе — только журнал
// доставок подписок (префикс gateway.) и очередь неразобранных. Подписки:
// tenant.member.changed (сброс сессий и решений), device.binding.changed
// (сброс решений), tenant.status.changed (кэш состояния организации).
// Сборка — wire.go, порядок запуска и остановки — internal/platform/svc.
//
// Подкоманды:
//
//	gateway [serve]   запустить сервис (по умолчанию)
//	gateway version   напечатать версию сборки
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
// (Dockerfile.service): у сервиса своя версия, тег gateway/vX.Y.Z.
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
	case "version":
		_, err := fmt.Fprintln(stdout, version)
		return err
	default:
		return fmt.Errorf("неизвестная подкоманда %q", cmd)
	}
}
