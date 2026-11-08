// Команда tenant — выделенный сервис Tenant Management (R2.5.6) по шаблону
// cmd/<service> (R2.5.1): контракт alveola.tenant.v1.TenantService на
// grpc.addr (организации, участники и приглашения, площадки и роли на них,
// заявки на данные), очередь заданий схемы tenants (окончание пробного
// периода), проекции занятого правилами и устройствами (rules.changed,
// device.binding.changed) и публикация tenants.outbox. Устройства и правила
// площадок — Device Identity и Monitoring & Rules по gRPC. Сборка — wire.go,
// порядок запуска и остановки — internal/platform/svc.
//
// Подкоманды:
//
//	tenant [serve]           запустить сервис (по умолчанию)
//	tenant version           напечатать версию сборки
//	tenant tenant …          служебные операции над организациями (как alveola tenant)
//	tenant outbox-publisher  публикатор отношений tenants.outbox: отдельный
//	                         Deployment образа сервиса со своей учётной
//	                         записью и ключом Permify
//
// Служебные подкоманды в кластере запускаются в поде сервиса (kubectl exec,
// бинарный файл /service): у других пользователей базы прав на схему
// tenants нет (13-runbook.md).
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

	"alveola/internal/platform/authz/permify/relpub"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	tenantassembly "alveola/internal/tenant/adapter/assembly"
	tenantcli "alveola/internal/tenant/adapter/cli"
)

// version подставляется при сборке: -ldflags "-X main.version=<версия>"
// (Dockerfile.service): у сервиса своя версия, тег tenant/vX.Y.Z.
var version = "dev"

// prog — имя программы в справке подкоманд: в образе это /service.
const prog = "tenant"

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
	case "tenant":
		return tenantCmd(ctx, args[1:], stdout)
	case "outbox-publisher":
		if len(args) != 1 {
			return fmt.Errorf("outbox-publisher: лишние аргументы %q", args[1:])
		}
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		return relpub.Run(ctx, cfg, tenantassembly.RelationPublisher, version)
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

// tenantCmd — служебные операции над организациями (tenantcli.Run)
// пользователем сервиса: события — в tenants.outbox, их публикует шина
// сервиса.
func tenantCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return tenantcli.Run(ctx, nil, prog, nil, stdout)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer cleanup()
	svc, err := tenantassembly.OutboxService(pool, clock.System{})
	if err != nil {
		return err
	}
	return tenantcli.Run(ctx, svc, prog, args, stdout)
}
