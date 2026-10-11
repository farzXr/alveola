// Package postgres — миграции PostgreSQL в формате goose, встроенные в
// бинарь (00-conventions.md, раздел 10.2), и их запуск.
//
// Имя файла — номер из идентификатора задачи, схема и суть:
// R0.2.4, первая миграция → 0020401_platform_roles.sql. Применённая
// миграция не редактируется: изменение — только новой миграцией.
//
// Миграции выполняет владелец схем alveola_owner (pg.migrate_dsn), а не
// пользователь приложения: у приложения нет права CREATE, и ошибочная
// миграция не может выполниться от его имени.
package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// FS — файлы миграций.
//
//go:embed *.sql
var FS embed.FS

// Команды Run.
const (
	CommandUp     = "up"
	CommandDown   = "down"
	CommandStatus = "status"
)

// Run выполняет команду goose над базой dsn и печатает результат в out:
//
//	up      применить все неприменённые миграции
//	down    откатить одну последнюю миграцию
//	status  перечень миграций и время применения
//
// Одновременный запуск с двух реплик или из двух задач исключён
// консультативной блокировкой сеанса: второй запуск ждёт первого.
// Параметры opts — ключи миграций, переносящих персональные данные в
// шифротекст (WithFieldKeys, R0.10.8).
func Run(ctx context.Context, dsn, command string, out io.Writer, opts ...Option) (err error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	goMigs := gooseGoMigrations()
	for _, g := range contactMigrations(o) {
		goMigs = append(goMigs, g.migration)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// Текст ошибки разбора содержит строку подключения: пользователя и
		// узел всегда, пароль — там, где маскировка pgx его не распознаёт.
		return errors.New("pg.migrate_dsn: строка подключения не разбирается")
	}
	db := stdlib.OpenDB(*cfg)
	defer func() { err = errors.Join(err, db.Close()) }()

	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, FS,
		goose.WithSessionLocker(locker),
		// Таблицы river — Go-миграциями (river.go); перенос адресов в
		// шифротекст — contacts.go.
		goose.WithGoMigrations(goMigs...),
	)
	if err != nil {
		return fmt.Errorf("миграции: %w", err)
	}

	switch command {
	case CommandUp:
		res, err := p.Up(ctx)
		printResults(out, res)
		if err != nil {
			return fmt.Errorf("migrate up: %w", err)
		}
		if len(res) == 0 {
			_, err = fmt.Fprintln(out, "новых миграций нет")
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
		return printStatus(ctx, out, p)
	default:
		return fmt.Errorf("неизвестная команда миграций %q; доступны: up, down, status", command)
	}
}

func printResults(out io.Writer, res []*goose.MigrationResult) {
	for _, r := range res {
		status := "ok"
		if r.Error != nil {
			status = "ошибка: " + r.Error.Error()
		}
		// Ошибка вывода не меняет результат миграции.
		fmt.Fprintf(out, "%-4s %s (%s) %s\n", r.Direction, migrationName(r.Source), r.Duration.Round(1e6), status) //nolint:errcheck // см. комментарий
	}
}

func printStatus(ctx context.Context, out io.Writer, p *goose.Provider) error {
	statuses, err := p.Status(ctx)
	if err != nil {
		return fmt.Errorf("migrate status: %w", err)
	}
	for _, s := range statuses {
		applied := "не применена"
		if s.State == goose.StateApplied {
			applied = s.AppliedAt.UTC().Format("2006-01-02 15:04:05 MST")
		}
		if _, err := fmt.Fprintf(out, "%-40s %s\n", migrationName(s.Source), applied); err != nil {
			return err
		}
	}
	return nil
}
