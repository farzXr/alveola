// Команда alveola — единственный исполняемый файл платформы на R0–R1:
// все модули домена работают в одном процессе (go-module-structure.md,
// раздел 1).
//
// Подкоманды:
//
//	alveola [serve]                  запустить слушатели HTTP (по умолчанию)
//	alveola migrate [clickhouse] up|down|status  миграции PostgreSQL либо ClickHouse
//	alveola migrate permify          схема отношений движка авторизации (R1.3.1)
//	alveola migrate schemas          Avro-схемы топиков в реестре схем (R2.2.3)
//	alveola dlq replay               переигрывание очереди неразобранных (R2.2.4)
//	alveola tenant create|show       служебные операции над организациями (R0.3.1)
//	alveola device import|register|resolve|token  служебные операции над устройствами (R0.3.2, R0.3.3, R0.5.1)
//	alveola webpush keys             пара ключей VAPID канала Web Push (R0.8.6)
//	alveola firmware publish|releases|rollout …  обновление прошивки по воздуху (R1.2.1)
//	alveola outbox-publisher tenant|device  публикатор отношений движка авторизации (R1.3.2)
//	alveola data retry|replay-deletions|replay-telemetry  заявки на данные (R1.5.3, R1.5.4), повтор показаний в ClickHouse после восстановления (R2.1.3)
//	alveola status show|incident …|maintenance …  сводка состояния платформы: инциденты и окна обслуживания (R1.7.2)
//	alveola version                  напечатать версию сборки
//
// main отделён от run, чтобы os.Exit не выполнялся в области видимости
// отложенных вызовов: os.Exit их не запускает, и cleanup Wire-инжектора
// (сброс буферов трассировки, закрытие пулов) не сработал бы
// (go-module-structure.md, раздел 4).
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
)

// version подставляется при сборке: -ldflags "-X main.version=<версия>"
// (цель make bin и Dockerfile). Значение по умолчанию означает локальную
// сборку без метаданных.
var version = "dev"

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("остановка с ошибкой", "err", err)
		os.Exit(1) // здесь все defer из run уже отработали
	}
}

// run разбирает подкоманду и выполняет её до завершения или до SIGINT/
// SIGTERM. Сигнал отменяет ctx; подкоманда обязана корректно завершить
// начатую работу и вернуть nil.
func run(ctx context.Context, args []string, stdout io.Writer) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		if len(args) > 0 {
			return fmt.Errorf("serve: лишние аргументы %q", args)
		}
		return serve(ctx)
	case "migrate":
		return migrate(ctx, args, stdout)
	case "tenant":
		return tenantCmd(ctx, args, stdout)
	case "device":
		return deviceCmd(ctx, args, stdout)
	case "webpush":
		return webpushCmd(ctx, args, stdout)
	case "firmware":
		return firmwareCmd(ctx, args, stdout)
	case "outbox-publisher":
		return outboxPublisherCmd(ctx, args, stdout)
	case "data":
		return dataCmd(ctx, args, stdout)
	case "dlq":
		return dlq(ctx, args, stdout)
	case "status":
		return statusCmd(ctx, args, stdout)
	case "version":
		_, err := fmt.Fprintf(stdout, "alveola %s\n", version)
		return err
	default:
		return fmt.Errorf("неизвестная подкоманда %q; доступны: serve, migrate, tenant, device, webpush, firmware, outbox-publisher, data, version", cmd)
	}
}
