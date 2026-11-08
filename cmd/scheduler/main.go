// Команда scheduler — выделенный сервис Scheduler (R2.5.6) по шаблону
// cmd/<service> (R2.5.1): очередь заданий схемы scheduler — периодические
// задания (очистка outbox и журнала действий, сроки заявок), выгрузка и сага
// удаления данных организации, — подписки tenant.data-request.created и
// tenant.status.changed. Входящего контракта нет; владельцы данных — по
// gRPC. Активную реплику выбирает Kubernetes Lease (leader.lease; сверка
// R0.10.6, G1-77). Сборка — wire.go, порядок запуска и остановки —
// internal/platform/svc.
//
// Подкоманды:
//
//	scheduler [serve]   запустить сервис (по умолчанию)
//	scheduler version   напечатать версию сборки
//	scheduler data …    возобновление удаления и повтор журнала уничтожений
//	                    ключей (как alveola data retry|replay-deletions)
//
// data в кластере запускается в поде сервиса (kubectl exec, бинарный файл
// /service): очередь схемы scheduler — только у пользователя сервиса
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

	"alveola/internal/platform/config"
)

// version подставляется при сборке: -ldflags "-X main.version=<версия>"
// (Dockerfile.service): у сервиса своя версия, тег scheduler/vX.Y.Z.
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
	case "data":
		return dataCmd(ctx, args[1:], stdout)
	default:
		return fmt.Errorf("неизвестная подкоманда %q", cmd)
	}
}
