package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/rivermigrate"
)

// Таблицы очереди заданий river (13a-technology-stack.md, раздел 5)
// создаются Go-миграциями goose, а не SQL-файлами: их DDL принадлежит
// библиотеке и применяется её же мигратором rivermigrate — в схему
// владельца очереди.
//
// Go-миграция river выполняется БЕЗ общей транзакции goose (GoFunc.RunDB):
// миграция river 004 добавляет значение pending в перечисление
// river_job_state, а 006 его использует, и PostgreSQL не позволяет
// использовать новое значение перечисления в транзакции, которая его
// добавила («unsafe use of new value», SQLSTATE 55P04). rivermigrate сам
// выполняет каждую свою миграцию в отдельной транзакции и ведёт учёт
// применённых версий в таблице river_migration схемы, поэтому прерванная
// миграция при повторном запуске продолжается с места остановки.
//
// Целевая версия river закреплена в каждой миграции. Обновление
// библиотеки с новыми миграциями river не меняет схему молча: переход —
// новая Go-миграция goose с новой целевой версией (применённая миграция
// не редактируется, 00-conventions.md, раздел 10.2).
//
// squawk (шаг 6) проверяет только SQL-файлы; DDL river проверен её
// разработчиками и применяется к пустым таблицам.

// riverSchemaVersion — последняя версия миграций river v0.48 (линия main:
// 001…008).
const riverSchemaVersion = 8

// goMigration — Go-миграция с именем для вывода migrate up/status: у
// зарегистрированной Go-миграции нет файла, и goose печатает пустой путь.
type goMigration struct {
	name      string
	migration *goose.Migration
}

// goMigrations — Go-миграции в порядке номеров. Номер выводится из
// идентификатора задачи так же, как у SQL-файлов.
var goMigrations = []goMigration{
	// R0.2.9: очередь внутрипроцессной шины (platform/msgbus/inproc) в
	// схеме platform.
	riverMigration(20902, "0020902_platform_river.go", "platform", 0, riverSchemaVersion),
	// R0.3.5: очередь Monitoring & Rules в схеме rules — напоминания по
	// неподтверждённым тревогам ставятся в одной транзакции с изменением
	// тревоги (решение Р-3; 06-data-contracts.md, раздел 4.1.2). Клиент
	// (jobs.New(pool, jobs.Config{Schema: "rules"})) подключает R0.7.4.
	riverMigration(30502, "0030502_rules_river.go", "rules", 0, riverSchemaVersion),
	// R0.4.4: очередь Tenant Management в схеме tenants — периодическое
	// задание истечения пробного периода (FR-42); далее — приостановка за
	// неоплату (FR-43, R3). Схема и GRANT USAGE для alveola_app — из
	// 0030101_tenants_schema.sql.
	riverMigration(40403, "0040403_tenants_river.go", "tenants", 0, riverSchemaVersion),
	// R0.8.2: очередь доставки Notifications в схеме notifications —
	// таблица-очередь оповещений (16-roadmap-backlog.md, раздел 2.1: на
	// R0–R1 «таблица-очередь + outbox, приоритет сортировкой»; RabbitMQ —
	// R2, решение Р-12). Задание ставится в одной транзакции с записью
	// журнала доставки. Схема и GRANT USAGE для alveola_app — из
	// 0030601_notifications_schema.sql.
	riverMigration(80201, "0080201_notifications_river.go", "notifications", 0, riverSchemaVersion),
	// R1.1.6: очередь модуля device/provisioning в схеме devices —
	// периодическое задание окна перекрытия ротации: отзыв прежних
	// сертификатов с причиной SUPERSEDED (10f/03, step5OwnerRule) и отметка
	// истёкших. Схема и GRANT USAGE для alveola_app — из
	// 0030201_devices_schema.sql.
	riverMigration(1010603, "1010603_devices_river.go", "devices", 0, riverSchemaVersion),
	// R1.5.1: очередь модуля Scheduler в схеме scheduler (06-data-contracts.md,
	// раздел 4.2) — периодические задания, которые ставит лидер river, и
	// задания заявок на выгрузку и удаление данных (R1.5.2–R1.5.5). Схема
	// и GRANT USAGE для alveola_app — из 1050101_scheduler_schema.sql.
	riverMigration(1050102, "1050102_scheduler_river.go", "scheduler", 0, riverSchemaVersion),
}

// riverMigration — Go-миграция, переводящая таблицы river в схеме schema
// с версии from на версию to (подъём) и обратно (откат). from = 0 —
// таблиц river в схеме ещё нет: откат удаляет их полностью.
func riverMigration(version int64, name, schema string, from, to int) goMigration {
	up := func(ctx context.Context, db *sql.DB) error {
		if err := migrateRiver(ctx, db, schema, rivermigrate.DirectionUp, to); err != nil {
			return err
		}
		return grantRiver(ctx, db, schema)
	}
	down := func(ctx context.Context, db *sql.DB) error {
		target := from
		if target == 0 {
			target = -1 // все миграции river вниз
		}
		return migrateRiver(ctx, db, schema, rivermigrate.DirectionDown, target)
	}
	return goMigration{
		name: name,
		migration: goose.NewGoMigration(version,
			&goose.GoFunc{RunDB: up},
			&goose.GoFunc{RunDB: down},
		),
	}
}

func migrateRiver(ctx context.Context, db *sql.DB, schema string, dir rivermigrate.Direction, target int) error {
	m, err := rivermigrate.New(riverdatabasesql.New(db), &rivermigrate.Config{Schema: schema})
	if err != nil {
		return fmt.Errorf("river: мигратор схемы %s: %w", schema, err)
	}
	if _, err := m.Migrate(ctx, dir, &rivermigrate.MigrateOpts{TargetVersion: target}); err != nil {
		return fmt.Errorf("river: миграции схемы %s (%s, версия %d): %w", schema, dir, target, err)
	}
	return nil
}

// grantRiver выдаёт рабочей роли права на таблицы, последовательности и
// функции river в схеме: клиент river работает пользователем приложения
// alveola (через alveola_app), а таблицы создал владелец схем. Права
// выдаются поимённо на объекты river_*, а не ON ALL TABLES IN SCHEMA: в
// той же схеме лежат таблицы, рабочей роли недоступные
// (platform.failed_messages, И-7), и будущая миграция river выдала бы
// права и на них. DDL во время работы (REINDEX) клиенту не нужен —
// переиндексация river выключена (platform/msgbus/inproc, platform/jobs).
func grantRiver(ctx context.Context, db *sql.DB, schema string) error {
	grants, err := riverGrants(ctx, db, schema)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	for _, q := range grants {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return errors.Join(fmt.Errorf("river: права в схеме %s (%s): %w", schema, q, err), tx.Rollback())
		}
	}
	return tx.Commit()
}

// riverGrants — команды GRANT на объекты river_* схемы.
func riverGrants(ctx context.Context, db *sql.DB, schema string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
		-- relname::text: без приведения общий тип колонки UNION — name
		-- (63 байта), и сигнатура функции ниже обрезалась бы.
		SELECT c.relkind::text, c.relname::text
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind IN ('r', 'S') AND c.relname LIKE 'river\_%'
		UNION ALL
		-- Функции: EXECUTE у PUBLIC снят умолчанием 0020402_platform_schema.sql,
		-- а river вызывает river_job_state_in_bitmask в запросах вставки
		-- уникальных заданий.
		SELECT 'f', p.oid::regprocedure::text
		FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname = $1 AND p.proname LIKE 'river\_%'
		ORDER BY 2`, schema)
	if err != nil {
		return nil, fmt.Errorf("river: объекты схемы %s: %w", schema, err)
	}
	defer rows.Close() //nolint:errcheck // ошибка чтения проверяется rows.Err
	var grants []string
	for rows.Next() {
		var kind, name string
		if err := rows.Scan(&kind, &name); err != nil {
			return nil, err
		}
		switch kind {
		case "S":
			grants = append(grants, `GRANT USAGE, SELECT, UPDATE ON SEQUENCE `+pgx.Identifier{schema, name}.Sanitize()+` TO alveola_app`)
		case "f":
			// regprocedure уже содержит схему, экранированное имя и типы
			// аргументов: platform.river_job_state_in_bitmask(bit,platform.river_job_state).
			grants = append(grants, `GRANT EXECUTE ON FUNCTION `+name+` TO alveola_app`)
		default:
			grants = append(grants, `GRANT SELECT, INSERT, UPDATE, DELETE ON `+pgx.Identifier{schema, name}.Sanitize()+` TO alveola_app`)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("river: объекты схемы %s: %w", schema, err)
	}
	return grants, nil
}

// MigrateRiverSchema создаёт схему schema (если её нет) с таблицами river
// текущей закреплённой версии и правами рабочей роли — тем же кодом, что
// Go-миграция, но вне перечня goose. Для интеграционных тестов
// platform/jobs и модулей, которым нужна очередь в отдельной схеме базы
// теста; в dev и в кластере таблицы создаёт только alveola migrate.
// dsn — владелец схем (pg.migrate_dsn).
func MigrateRiverSchema(ctx context.Context, dsn, schema string) (err error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// Как в Run: текст ошибки разбора содержит строку подключения.
		return errors.New("pg.migrate_dsn: строка подключения не разбирается")
	}
	db := stdlib.OpenDB(*cfg)
	defer func() { err = errors.Join(err, db.Close()) }()
	s := pgx.Identifier{schema}.Sanitize()
	for _, q := range []string{
		`CREATE SCHEMA IF NOT EXISTS ` + s,
		`REVOKE ALL ON SCHEMA ` + s + ` FROM PUBLIC`,
		`GRANT USAGE ON SCHEMA ` + s + ` TO alveola_app`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("river: схема %s: %w", schema, err)
		}
	}
	if err := migrateRiver(ctx, db, schema, rivermigrate.DirectionUp, riverSchemaVersion); err != nil {
		return err
	}
	return grantRiver(ctx, db, schema)
}

// sourceName — имя миграции для вывода: путь SQL-файла либо имя
// Go-миграции.
func sourceName(s *goose.Source) string {
	if s.Path != "" {
		return s.Path
	}
	for _, g := range goMigrations {
		if g.migration.Version == s.Version {
			return g.name
		}
	}
	return fmt.Sprintf("%07d (go)", s.Version)
}

func gooseGoMigrations() []*goose.Migration {
	out := make([]*goose.Migration, len(goMigrations))
	for i, g := range goMigrations {
		out[i] = g.migration
	}
	return out
}
