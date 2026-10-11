package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"

	"alveola/internal/platform/ch"
	"alveola/internal/platform/config"
	chmigrations "alveola/migrations/clickhouse"
	pgmigrations "alveola/migrations/postgres"
)

// migrateUsage — справка подкоманды migrate.
const migrateUsage = "использование: alveola migrate up|down|status (PostgreSQL) | alveola migrate clickhouse up|down|status"

// migrate выполняет миграции:
//
//	alveola migrate up|down|status             PostgreSQL от владельца схем (pg.migrate_dsn)
//	alveola migrate clickhouse up|down|status  ClickHouse (раздел ch, R0.3.4)
//
// Хранилища мигрируются отдельными вызовами: у каждого своя таблица
// версий, а откат (down) осмыслен только для одного из них. make migrate и
// задача Kubernetes до выката (R0.3.9) выполняют обе команды up.
func migrate(ctx context.Context, args []string, stdout io.Writer) error {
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
