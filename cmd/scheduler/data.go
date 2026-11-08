package main

import (
	"context"
	"io"

	admingrpc "alveola/internal/admin/adapter/grpcclient"
	"alveola/internal/platform/config"
	"alveola/internal/platform/pg"
	schedulercli "alveola/internal/scheduler/adapter/cli"
	tenantgrpc "alveola/internal/tenant/adapter/grpcclient"
)

// prog — имя программы в справке подкоманд: в образе это /service.
const prog = "scheduler"

// dataCmd — data retry|replay-deletions (schedulercli.Run) пользователем
// сервиса: заявки — Tenant по gRPC (services.tenant), уничтожение ключей —
// сервис admin (services.admin), задания — в очередь схемы scheduler.
func dataCmd(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return schedulercli.Run(ctx, schedulercli.Deps{Prog: prog}, nil, stdout)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	tenants, closeTenants, err := tenantgrpc.Dial(cfg.Services.Tenant, cfg.GRPC)
	if err != nil {
		return err
	}
	defer closeTenants()
	keys, closeKeys, err := admingrpc.Dial(cfg.Services.Admin, cfg.GRPC)
	if err != nil {
		return err
	}
	defer closeKeys()
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer cleanup()
	return schedulercli.Run(ctx, schedulercli.Deps{Pool: pool, Config: cfg, Tenants: tenants, Keys: keys, Prog: prog},
		args, stdout)
}
