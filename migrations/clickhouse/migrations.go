// Package clickhouse — миграции ClickHouse в формате goose, встроенные в
// бинарь (00-conventions.md, раздел 10.2): отдельная таблица версий
// goose_db_version в базе ch.database.
//
// Имя файла — номер из идентификатора задачи, схема и суть, как у
// миграций PostgreSQL: R0.3.4 → 0030401_telemetry_readings.sql. Номера
// двух хранилищ независимы: у каждого своя таблица версий. Применённая
// миграция не редактируется.
//
// Каждый файл начинается с «-- +goose NO TRANSACTION»: транзакций DDL в
// ClickHouse нет, и goose не должен их открывать.
package clickhouse

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/pressly/goose/v3"
)

// Cluster — кластер ClickHouse в ON CLUSTER и Distributed миграций с
// R2.1.3: так он назван в ClickHouseInstallation
// (deploy/staging/clickhouse.yaml), в dev и в тестах
// (deploy/compose/clickhouse/cluster.xml).
const Cluster = "alveola"

// FS — файлы миграций.
//
//go:embed *.sql
var FS embed.FS

// Команды Run — те же, что у миграций PostgreSQL.
const (
	CommandUp     = "up"
	CommandDown   = "down"
	CommandStatus = "status"
)

// Run выполняет команду goose над базой opts.Auth.Database и печатает
// результат в out. Перед командой создаёт базу, если её нет: таблица
// версий goose живёт в ней же, и подключиться к несуществующей базе
// нельзя.
//
// Одновременный запуск с двух реплик исключён тем, что миграции
// выполняет одна задача Kubernetes до выката (R0.3.9); консультативных
// блокировок, как у PostgreSQL, в ClickHouse нет.
//
// Таблица версий goose — нереплицируемая, на узле, к которому подключена
// задача миграций: на кластере (R2.1.3) это всегда первый узел первого
// шарда (chi-alveola-alveola-0-0), а не общий сервис. Там же лежали
// таблицы R0–R1, которые переносит 0210301; DDL самих миграций
// выполняется ON CLUSTER на всех узлах.
func Run(ctx context.Context, opts *ch.Options, command string, out io.Writer) (err error) {
	if err := createDatabase(ctx, opts); err != nil {
		return err
	}
	db := ch.OpenDB(opts)
	defer func() { err = errors.Join(err, db.Close()) }()

	p, err := goose.NewProvider(goose.DialectClickHouse, db, FS)
	if err != nil {
		return fmt.Errorf("миграции ClickHouse: %w", err)
	}
	switch command {
	case CommandUp:
		res, err := p.Up(ctx)
		printResults(out, res)
		if err != nil {
			return fmt.Errorf("migrate up: %w", err)
		}
		if len(res) == 0 {
			_, err = fmt.Fprintln(out, "новых миграций ClickHouse нет")
		}
		return err
	case CommandDown:
		res, err := p.Down(ctx)
		if res != nil {
			printResults(out, []*goose.MigrationResult{res})
		}
		if err != nil {
			return fmt.Errorf("migrate down: %w", err)
		}
		return nil
	case CommandStatus:
		statuses, err := p.Status(ctx)
		if err != nil {
			return fmt.Errorf("migrate status: %w", err)
		}
		for _, s := range statuses {
			applied := "не применена"
			if s.State == goose.StateApplied {
				applied = s.AppliedAt.UTC().Format("2006-01-02 15:04:05 MST")
			}
			if _, err := fmt.Fprintf(out, "%-40s %s\n", s.Source.Path, applied); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("неизвестная команда миграций %q; доступны: up, down, status", command)
	}
}

// createDatabase создаёт базу миграций на всех узлах кластера (ON CLUSTER:
// реплицируемые таблицы миграций создаются в ней на каждом узле),
// подключившись к служебной базе default. Имя базы проверено валидатором
// конфигурации (ch_identifier) и дополнительно заключено в обратные
// кавычки.
func createDatabase(ctx context.Context, opts *ch.Options) (err error) {
	admin := *opts
	admin.Auth.Database = "default"
	db := ch.OpenDB(&admin)
	defer func() { err = errors.Join(err, db.Close()) }()
	if _, err := db.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS `"+opts.Auth.Database+"` ON CLUSTER "+Cluster); err != nil {
		return fmt.Errorf("ClickHouse: база %s: %w", opts.Auth.Database, err)
	}
	return nil
}

func printResults(out io.Writer, res []*goose.MigrationResult) {
	for _, r := range res {
		status := "ok"
		if r.Error != nil {
			status = "ошибка: " + r.Error.Error()
		}
		// Ошибка вывода не меняет результат миграции.
		fmt.Fprintf(out, "%-4s %s (%s) %s\n", r.Direction, r.Source.Path, r.Duration.Round(1e6), status) //nolint:errcheck // см. комментарий
	}
}
