// Команда admin — выделенный сервис Platform Admin & Audit (R2.5.6) по
// шаблону cmd/<service> (R2.5.1): контракт alveola.admin.v1.PlatformAdminService
// на grpc.addr (журнал операторов, журнал действий организации, сводка
// состояния платформы, уничтожение ключей организации), подписки
// activity.recorded и tenant.status.changed, вебхук Alertmanager на
// http.ops_addr (инциденты сводки состояния). Название организации и тариф
// — Tenant по gRPC. Сборка — wire.go, порядок запуска и остановки —
// internal/platform/svc.
//
// Подкоманды:
//
//	admin [serve]    запустить сервис (по умолчанию)
//	admin version    напечатать версию сборки
//	admin status …   сводка состояния платформы (как alveola status)
//
// status в кластере запускается в поде сервиса (kubectl exec, бинарный файл
// /service): права на схему audit — только у пользователя сервиса
// (13-runbook.md).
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

	admincli "alveola/internal/admin/adapter/cli"
	"alveola/internal/platform/config"
)

// version подставляется при сборке: -ldflags "-X main.version=<версия>"
// (Dockerfile.service): у сервиса своя версия, тег admin/vX.Y.Z.
var version = "dev"

// prog — имя программы в справке подкоманд: в образе это /service.
const prog = "admin"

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
	case "status":
		return admincli.Run(ctx, prog, args[1:], stdout)
	default:
		return fmt.Errorf("неизвестная подкоманда %q", cmd)
	}
}
