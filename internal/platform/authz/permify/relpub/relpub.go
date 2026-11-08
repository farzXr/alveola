// Package relpub — процесс публикатора отношений движка авторизации
// (R1.3.2): записи RELATION одной исходящей таблицы → Permify и сверка
// таблиц её владельца данных с движком (R1.3.4). Его запускают монолит
// (alveola outbox-publisher tenant|device) и сервисы — владельцы таблиц
// (tenant outbox-publisher, devices outbox-publisher; R2.5.6), каждый
// отдельным Deployment со своим ServiceAccount и своим ключом Permify
// (13a-technology-stack.md, раздел 6.2, п. 4): только у него есть код записи
// в движок. Что отличает таблицы — Spec; порядок запуска и остановки один.
package relpub

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"golang.org/x/sync/errgroup"

	"alveola/internal/platform/authz/permify"
	"alveola/internal/platform/authz/permify/graph"
	"alveola/internal/platform/authz/permify/outboxsink"
	"alveola/internal/platform/authz/relation"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/outbox"
	"alveola/internal/platform/pg"
)

// Spec — публикатор одной исходящей таблицы: таблица, типы сущностей,
// которые ей разрешено писать (authorization-model.md, раздел 4), служебная
// роль аренды записей (пусто — alveola_outbox_publisher, И-3) и сверка
// владельца данных с движком.
type Spec struct {
	Table    outbox.Table
	Entities []string
	Role     pg.SystemRole
	Check    func(pool *pg.Pool, g *graph.Reader, w *relation.Writer, logger *slog.Logger) outbox.Check
}

// Run выполняет публикатор до отмены ctx. Процесс берёт из таблицы ТОЛЬКО
// записи RELATION (outbox.PublisherOptions.Kinds) — доменные события той же
// таблицы публикует шина владельца, — и применяет их в Permify. Сверка — при
// запуске и затем раз в 15 минут; ненулевое число расхождений —
// alveola_outbox_drift_total{check="authz_relation"} и исправляющие записи
// RELATION. Служебный слушатель (http.ops_addr) отдаёт /healthz, /readyz и
// /metrics.
func Run(ctx context.Context, cfg config.Config, spec Spec, version string) error {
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
	pub, rec, err := New(cfg, pool, spec, clock.System{}, tel.Logger)
	if err != nil {
		return err
	}
	health := httpx.NewHealth()
	health.AddCheck("postgres", pool.Ping)
	ops := newOps(cfg, tel, health)

	tel.Logger.InfoContext(ctx, "публикатор отношений запущен", "table", spec.Table.String())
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
	g.Go(func() error {
		// Первая сверка — сразу при запуске, а не через период: перезапуск
		// публикатора — способ принудительной сверки (13-runbook.md,
		// плейбук 4.16, шаг 4).
		if _, err := rec.RunOnce(gctx); err != nil && gctx.Err() == nil {
			tel.Logger.ErrorContext(gctx, "сверка отношений", "err", err)
		}
		return rec.Run(gctx)
	})
	return g.Wait()
}

// New собирает публикатор: записи RELATION таблицы → Permify (ключ
// permify.token — publisher), дефектные записи — в platform.failed_messages
// (шифрование ключом crypto.master_key); и сверщик владельца данных
// таблицы (R1.3.4).
func New(cfg config.Config, pool *pg.Pool, spec Spec, clk clock.Clock,
	logger *slog.Logger) (*outbox.Publisher, *outbox.Reconciler, error) {
	cipher, err := crypto.FromConfig(cfg.Crypto)
	if err != nil {
		return nil, nil, err
	}
	dlq, err := msgbus.NewFailedMessages(pool, cipher, clk, nil)
	if err != nil {
		return nil, nil, err
	}
	client, err := permify.New(cfg.Permify, nil)
	if err != nil {
		return nil, nil, err
	}
	sink, err := outboxsink.New(client, spec.Table, spec.Entities, dlq, outboxsink.SinkOptions{Clock: clk, Logger: logger})
	if err != nil {
		return nil, nil, err
	}
	pub, err := outbox.NewPublisher(pool, spec.Table, sink, outbox.PublisherOptions{
		Kinds: []outbox.Kind{outbox.KindRelation}, Role: spec.Role, Logger: logger,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("публикатор отношений %s: %w", spec.Table, err)
	}
	writer, err := relation.NewWriter(spec.Table, clk)
	if err != nil {
		return nil, nil, err
	}
	rec, err := outbox.NewReconciler(outbox.ReconcilerOptions{Logger: logger},
		spec.Check(pool, graph.New(client), writer, logger))
	if err != nil {
		return nil, nil, err
	}
	return pub, rec, nil
}

// newOps — служебный слушатель публикатора: зонды и метрики
// (alveola_outbox_* с меткой kind="RELATION", alveola_authz_relations_*).
func newOps(cfg config.Config, tel *otel.Telemetry, health *httpx.Health) *httpx.Server {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.Liveness())
	mux.Handle("GET /readyz", health.Readiness())
	mux.Handle("GET /metrics", tel.MetricsHandler())
	return httpx.NewServer("ops", cfg.HTTP.OpsAddr, mux, cfg.HTTP, tel.Logger)
}
