package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"

	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/ch"
	"alveola/internal/platform/config"
	"alveola/internal/platform/msgbus/avro"
	"alveola/internal/platform/pg"
	"alveola/internal/platform/schemareg"
	chmigrations "alveola/migrations/clickhouse"
	pgmigrations "alveola/migrations/postgres"
)

// migrateUsage — справка подкоманды migrate.
const migrateUsage = "использование: alveola migrate up|down|status (PostgreSQL) | alveola migrate clickhouse up|down|status | alveola migrate service-access | alveola migrate permify | alveola migrate schemas"

// migrate выполняет миграции:
//
//	alveola migrate up|down|status             PostgreSQL от владельца схем (pg.migrate_dsn)
//	alveola migrate clickhouse up|down|status  ClickHouse (раздел ch, R0.3.4)
//	alveola migrate permify                    схема отношений в Permify (раздел permify, R1.3.1)
//	alveola migrate schemas                    Avro-схемы топиков в реестре (kafka.schema_registry_url, R2.2.3)
//	alveola migrate service-access             права монолита на схемы выделенных сервисов (services.*, R2.5.2)
//
// Хранилища мигрируются отдельными вызовами: у каждого своя таблица
// версий, а откат (down) осмыслен только для одного из них. make migrate и
// задача Kubernetes до выката (R0.3.9) выполняют все три.
func migrate(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 1 && args[0] == "schemas" {
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		return migrateSchemas(ctx, cfg.Kafka, stdout)
	}
	if len(args) == 1 && args[0] == "permify" {
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		return migratePermify(ctx, cfg.Permify, stdout)
	}
	if len(args) == 1 && args[0] == "service-access" {
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		return migrateServiceAccess(ctx, cfg, stdout)
	}
	if len(args) == 2 && args[0] == "clickhouse" {
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		if err := chmigrations.Run(ctx, ch.Options(cfg.CH), args[1], stdout); err != nil {
			return fmt.Errorf("миграции ClickHouse: %w", err)
		}
		return nil
	}
	if len(args) != 1 {
		return errors.New(migrateUsage)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.PG.MigrateDSN.Reveal() == "" {
		return errors.New("pg.migrate_dsn не задан: миграции выполняет владелец схем alveola_owner")
	}
	opts, err := fieldKeys(cfg.Crypto)
	if err != nil {
		return err
	}
	if err := pgmigrations.Run(ctx, cfg.PG.MigrateDSN.Reveal(), args[0], stdout, opts...); err != nil {
		return fmt.Errorf("миграции PostgreSQL: %w", err)
	}
	return nil
}

// fieldKeys — ключи миграций, переносящих адреса учётных записей в
// шифротекст (0100803, R0.10.8): мастер-ключ и ключ имитовставки, если
// оба заданы (форма уже проверена при загрузке конфигурации). Без них
// перенос выполняется только на базе, где переносить нечего.
func fieldKeys(c config.Crypto) ([]pgmigrations.Option, error) {
	if c.MasterKey.Reveal() == "" || c.HMACKey.Reveal() == "" {
		return nil, nil
	}
	master, err := base64.StdEncoding.DecodeString(c.MasterKey.Reveal())
	if err != nil {
		return nil, fmt.Errorf("crypto.master_key: не base64: %w", err)
	}
	mac, err := base64.StdEncoding.DecodeString(c.HMACKey.Reveal())
	if err != nil {
		return nil, fmt.Errorf("crypto.hmac_key: не base64: %w", err)
	}
	return []pgmigrations.Option{pgmigrations.WithFieldKeys(master, mac)}, nil
}

// migrateServiceAccess приводит права монолита на схемы выделенных сервисов
// к конфигурации (R2.5.2–R2.5.5): задан services.notifications,
// services.telemetry_ingestion, services.monitoring, services.device_runtime,
// services.devices, а с R2.5.6 — services.tenant, services.identity,
// services.admin либо services.scheduler — отзыв прав на схему модуля,
// иначе — выдача.
// Шаг задачи миграций после migrate up: значение одно на маршрут
// вызовов и на права, и откат возвращает их тем же выкатом.
func migrateServiceAccess(ctx context.Context, cfg config.Config, stdout io.Writer) error {
	if cfg.PG.MigrateDSN.Reveal() == "" {
		return errors.New("pg.migrate_dsn не задан: членством управляет владелец схем alveola_owner")
	}
	conn, err := pgx.Connect(ctx, cfg.PG.MigrateDSN.Reveal())
	if err != nil {
		return fmt.Errorf("подключение владельца схем: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }() //nolint:errcheck // соединение команды закрывается перед выходом
	detached := map[string]bool{
		"notifications": cfg.Services.Notifications != "",
		"ingestion":     cfg.Services.TelemetryIngestion,
		"rules":         monitoringRemote(cfg),
		"runtime":       runtimeRemote(cfg),
		"devices":       devicesRemote(cfg),
		"tenants":       cfg.Services.Tenant != "",
		"profiles":      cfg.Services.Identity != "",
		"audit":         cfg.Services.Admin != "",
		"scheduler":     cfg.Services.Scheduler,
	}
	if err := pg.ApplyServiceAccess(ctx, conn, detached); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout,
		"service-access: notifications detached=%t ingestion detached=%t rules detached=%t runtime detached=%t devices detached=%t "+
			"tenants detached=%t profiles detached=%t audit detached=%t scheduler detached=%t\n",
		detached["notifications"], detached["ingestion"], detached["rules"], detached["runtime"], detached["devices"],
		detached["tenants"], detached["profiles"], detached["audit"], detached["scheduler"])
	return err
}

// migratePermify записывает схему отношений (permify.Schema — копия
// authorization-model.md, раздел 1) в арендатора permify.tenant и печатает
// её версию. Permify хранит каждую запись новой версией и проверяет по
// последней, поэтому повтор безопасен, а откат — запись прежней схемы
// прежним бинарём. Изменение схемы, как изменение таблицы, — только
// совместимое с работающей версией приложения: на время выката старые
// реплики проверяют права по новой схеме (00-conventions.md, раздел 10.2).
func migratePermify(ctx context.Context, cfg config.Permify, stdout io.Writer) error {
	c, err := permify.New(cfg, nil)
	if err != nil {
		return err
	}
	version, err := c.WriteSchema(ctx, permify.Schema)
	if err != nil {
		return fmt.Errorf("схема отношений Permify: %w", err)
	}
	_, err = fmt.Fprintf(stdout, "permify: арендатор %s, версия схемы %s\n", c.Tenant(), version)
	return err
}

// migrateSchemas регистрирует Avro-схемы топиков (gen/avro — из
// 06-data-contracts.md, раздел 3) в реестре до выката кода, который ими
// пишет: шина ищет идентификатор своей схемы и не регистрирует её сама
// (R2.2.3). Реестр проверяет каждую схему правилом FULL_TRANSITIVE против
// всех прежних версий темы (06, раздел 6.1): несовместимая схема —
// ошибка, задача миграций отказывает, и выкат останавливается. Повтор
// безопасен: схема, уже зарегистрированная под темой, новой версии не
// создаёт.
//
// Перед регистрацией — режим совместимости реестра: реестр без правила
// FULL_TRANSITIVE принял бы любую схему, и защита контракта была бы мнимой.
// Отвергнутые схемы перечисляются все, а не первая.
func migrateSchemas(ctx context.Context, cfg config.Kafka, stdout io.Writer) error {
	if cfg.SchemaRegistryURL == "" {
		return errors.New("kafka.schema_registry_url не задан: схемы регистрируются в реестре схем")
	}
	reg, err := schemareg.New(cfg.SchemaRegistryURL, nil)
	if err != nil {
		return err
	}
	mode, err := reg.Compatibility(ctx)
	if err != nil {
		return err
	}
	if mode != schemareg.FullTransitive {
		return fmt.Errorf("реестр схем: режим совместимости %q, требуется %s (06-data-contracts.md, раздел 6.1)",
			mode, schemareg.FullTransitive)
	}
	catalog, err := avro.Embedded()
	if err != nil {
		return err
	}
	var failed []error
	for _, topic := range catalog.Topics() {
		s, _ := catalog.Schema(topic)
		if errs := avro.CheckRules(s); len(errs) > 0 {
			failed = append(failed, fmt.Errorf("%s: %w", topic, errors.Join(errs...)))
			continue
		}
		id, err := reg.Register(ctx, avro.Subject(topic), s.Text())
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", topic, err))
			continue
		}
		if _, err := fmt.Fprintf(stdout, "schemas: %s — схема %d\n", avro.Subject(topic), id); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("реестр схем отверг схемы: %w", errors.Join(failed...))
	}
	return nil
}
