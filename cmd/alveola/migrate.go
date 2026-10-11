package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"alveola/internal/platform/config"
	pgmigrations "alveola/migrations/postgres"
)

// migrate выполняет alveola migrate up|down|status над PostgreSQL от
// владельца схем (pg.migrate_dsn). В кластере вызывается задачей
// Kubernetes до выката (R0.3.9), локально — make migrate.
func migrate(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New("использование: alveola migrate up|down|status")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.PG.MigrateDSN.Reveal() == "" {
		return errors.New("pg.migrate_dsn не задан: миграции выполняет владелец схем alveola_owner")
	}
	if err := pgmigrations.Run(ctx, cfg.PG.MigrateDSN.Reveal(), args[0], stdout); err != nil {
		return fmt.Errorf("миграции PostgreSQL: %w", err)
	}
	return nil
}
