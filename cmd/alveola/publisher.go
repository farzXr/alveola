package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"golang.org/x/sync/errgroup"

	devicerepo "alveola/internal/device/identity/adapter/repo"
	devicerelations "alveola/internal/device/identity/app/relations"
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
	tenantrepo "alveola/internal/tenant/adapter/repo"
	tenantrelations "alveola/internal/tenant/app/relations"
)

// publisherUsage — справка подкоманды outbox-publisher.
const publisherUsage = "использование: alveola outbox-publisher tenant|device"

// relationPublisher — публикатор отношений одной исходящей таблицы:
// таблица, типы сущностей, которые ей разрешено писать
// (authorization-model.md, раздел 4), и сверка её владельца данных с
// движком (R1.3.4).
type relationPublisher struct {
	table    outbox.Table
	entities []string
	// role — служебная роль аренды записей; пусто — alveola_outbox_publisher
	// (И-3). Таблица devices.outbox — роль сервиса devices (И-23, R2.5.5):
	// при выделенном модуле публикатор работает пользователем alveola_devices.
	role  pg.SystemRole
	check func(pool *pg.Pool, g *graph.Reader, w *relation.Writer, logger *slog.Logger) outbox.Check
}

// relationPublishers — tenant-outbox-publisher и device-outbox-publisher
// (go-module-structure.md, раздел 1): у каждого свой владелец данных.
var relationPublishers = map[string]relationPublisher{
	"tenant": {table: tenantsOutbox, entities: []string{permify.TypeOrganization, permify.TypeSite},
		check: func(pool *pg.Pool, g *graph.Reader, w *relation.Writer, logger *slog.Logger) outbox.Check {
			c := tenantrelations.New(pool, tenantrepo.NewTenantRepo(), tenantrepo.NewMemberRepo(), tenantrepo.NewSiteRepo(),
				tenantrepo.NewSiteRoleRepo(), g, w, logger)
			return outbox.Check{Name: tenantrelations.CheckName, Run: c.Run}
		}},
	"device": {table: devicesOutbox, entities: []string{permify.TypeDevice}, role: pg.RoleDevicesPublisher,
		check: func(pool *pg.Pool, g *graph.Reader, w *relation.Writer, logger *slog.Logger) outbox.Check {
			c := devicerelations.New(pool, devicerepo.NewDeviceRepo(), g, w, logger)
			return outbox.Check{Name: devicerelations.CheckName, Run: c.Run}
		}},
}

// outboxPublisherCmd — публикатор отношений движка авторизации (R1.3.2):
// alveola outbox-publisher tenant|device. Отдельный процесс — в кластере
// отдельный Deployment со своим ServiceAccount и своим ключом Permify
// (13a-technology-stack.md, раздел 6.2, п. 4): только у него есть код
// записи в движок. Процесс берёт из исходящей таблицы ТОЛЬКО записи
// RELATION (outbox.PublisherOptions.Kinds) — доменные события той же
// таблицы публикует шина процесса serve, — и применяет их в Permify до
// остановки по сигналу. Тот же процесс сверяет таблицы своего владельца
// данных с движком (R1.3.4): при запуске и затем раз в 15 минут; ненулевое
// число расхождений — alveola_outbox_drift_total{check="authz_relation"} и
// исправляющие записи RELATION. Служебный слушатель (http.ops_addr) отдаёт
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
	pub, rec, err := newRelationPublisher(cfg, pool, rp, clock.System{}, tel.Logger)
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
	g.Go(func() error {
		// Первая сверка — сразу при запуске, а не через период: перезапуск
		// публикатора — способ принудительной сверки (13-runbook.md,
		// плейбук 4.16, шаг 4), и первый выкат переносит в движок
		// отношения организаций и устройств, созданных до R1.3.2.
		if _, err := rec.RunOnce(gctx); err != nil && gctx.Err() == nil {
			tel.Logger.ErrorContext(gctx, "сверка отношений", "err", err)
		}
		return rec.Run(gctx)
	})
	return g.Wait()
}

// newRelationPublisher собирает публикатор: записи RELATION таблицы →
// Permify (ключ permify.token — publisher), дефектные записи — в
// platform.failed_messages (шифрование ключом crypto.master_key); и
// сверщик владельца данных таблицы (R1.3.4).
func newRelationPublisher(cfg config.Config, pool *pg.Pool, rp relationPublisher, clk clock.Clock,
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
	sink, err := outboxsink.New(client, rp.table, rp.entities, dlq, outboxsink.SinkOptions{Clock: clk, Logger: logger})
	if err != nil {
		return nil, nil, err
	}
	pub, err := outbox.NewPublisher(pool, rp.table, sink, outbox.PublisherOptions{
		Kinds: []outbox.Kind{outbox.KindRelation}, Role: rp.role, Logger: logger,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("публикатор отношений %s: %w", rp.table, err)
	}
	writer, err := relation.NewWriter(rp.table, clk)
	if err != nil {
		return nil, nil, err
	}
	rec, err := outbox.NewReconciler(outbox.ReconcilerOptions{Logger: logger},
		rp.check(pool, graph.New(client), writer, logger))
	if err != nil {
		return nil, nil, err
	}
	return pub, rec, nil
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
