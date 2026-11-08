// Команда identity — выделенный сервис Identity & Access (R2.5.6) по
// шаблону cmd/<service> (R2.5.1): контракт alveola.identity.v1.IdentityService
// на grpc.addr (сверка профиля при входе, восстановление доступа, удаление
// учётных записей, федерация корпоративного провайдера), очередь писем
// восстановления доступа и подписка tenant.member.changed — через
// административный API Keycloak. Тариф организации для федерации — Tenant
// по gRPC. Сборка — wire.go, порядок запуска и остановки —
// internal/platform/svc.
//
// Подкоманды:
//
//	identity [serve]   запустить сервис (по умолчанию)
//	identity version   напечатать версию сборки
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
// (Dockerfile.service): у сервиса своя версия, тег identity/vX.Y.Z.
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
