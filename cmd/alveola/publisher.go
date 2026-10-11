package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"golang.org/x/sync/errgroup"

	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/authz/permify/outboxsink"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
)

// publisherUsage — справка подкоманды outbox-publisher.
const publisherUsage = "использование: alveola outbox-publisher tenant|device"

// relationPublisher — публикатор отношений одной исходящей таблицы:
// таблица и типы сущностей, которые ей разрешено писать
// (authorization-model.md, раздел 4).
type relationPublisher struct {
	table    outbox.Table
	entities []string
}

// relationPublishers — tenant-outbox-publisher и device-outbox-publisher
// (go-module-structure.md, раздел 1): у каждого свой владелец данных.
var relationPublishers = map[string]relationPublisher{
	"tenant": {table: tenantsOutbox, entities: []string{permify.TypeOrganization, permify.TypeSite}},
	"device": {table: devicesOutbox, entities: []string{permify.TypeDevice}},
}

// outboxPublisherCmd — публикатор отношений движка авторизации (R1.3.2):
// alveola outbox-publisher tenant|device. Отдельный процесс — в кластере
// отдельный Deployment со своим ServiceAccount и своим ключом Permify
// (13a-technology-stack.md, раздел 6.2, п. 4): только у него есть код
// записи в движок. Процесс берёт из исходящей таблицы ТОЛЬКО записи
// RELATION (outbox.PublisherOptions.Kinds) — доменные события той же
// таблицы публикует шина процесса serve, — и применяет их в Permify до
// остановки по сигналу. Служебный слушатель (http.ops_addr) отдаёт
// /healthz, /readyz и /metrics.
func outboxPublisherCmd(ctx context.Context, args []string, _ io.Writer) error {
	if len(args) != 1 {
		return errors.New(publisherUsage)
	}
	rp, ok := relationPublishers[args[0]]
	if !ok {
		return errors.New(publisherUsage)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	tel, stopTel, err := otel.New(ctx, cfg, otel.WithServiceVersion(version))
	if err != nil {
		return err
	}
	defer stopTel()
	tel.SetGlobal()
	pool, closePool, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return err
	}
	defer closePool()
	pub, err := newRelationPublisher(cfg, pool, rp, clock.System{}, tel.Logger)
	if err != nil {
		return err
	}
	health := httpx.NewHealth()
	health.AddCheck("postgres", pool.Ping)
	ops := newPublisherOps(cfg, tel, health)

	tel.Logger.InfoContext(ctx, "публикатор отношений запущен", "table", rp.table.String())
	g, gctx := errgroup.WithContext(ctx)
	opsCtx, stopOps := context.WithCancel(context.WithoutCancel(ctx))
	defer stopOps()
	g.Go(func() error { return ops.Serve(opsCtx) })
	g.Go(func() error {
		defer stopOps()
		<-gctx.Done()
		health.SetShuttingDown()
		return nil
	})
	g.Go(func() error { return pub.Run(gctx) })
	return g.Wait()
}

// newRelationPublisher собирает публикатор: записи RELATION таблицы →
// Permify (ключ permify.token — publisher), дефектные записи — в
// platform.failed_messages (шифрование ключом crypto.master_key).
func newRelationPublisher(cfg config.Config, pool *pg.Pool, rp relationPublisher, clk clock.Clock,
	logger *slog.Logger) (*outbox.Publisher, error) {
	cipher, err := crypto.FromConfig(cfg.Crypto)
	if err != nil {
		return nil, err
	}
	dlq, err := msgbus.NewFailedMessages(pool, cipher, clk, nil)
	if err != nil {
		return nil, err
	}
	client, err := permify.New(cfg.Permify, nil)
	if err != nil {
		return nil, err
	}
	sink, err := outboxsink.New(client, rp.table, rp.entities, dlq, outboxsink.SinkOptions{Clock: clk, Logger: logger})
	if err != nil {
		return nil, err
	}
	pub, err := outbox.NewPublisher(pool, rp.table, sink, outbox.PublisherOptions{
		Kinds: []outbox.Kind{outbox.KindRelation}, Logger: logger,
	})
	if err != nil {
		return nil, fmt.Errorf("публикатор отношений %s: %w", rp.table, err)
	}
	return pub, nil
}

// newPublisherOps — служебный слушатель публикатора: зонды и метрики
// (alveola_outbox_* с меткой kind="RELATION", alveola_authz_relations_*).
func newPublisherOps(cfg config.Config, tel *otel.Telemetry, health *httpx.Health) *httpx.Server {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.Liveness())
	mux.Handle("GET /readyz", health.Readiness())
	mux.Handle("GET /metrics", tel.MetricsHandler())
	return httpx.NewServer("ops", cfg.HTTP.OpsAddr, mux, cfg.HTTP, tel.Logger)
}
