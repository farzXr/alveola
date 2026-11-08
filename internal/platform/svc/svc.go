// Package svc — общая часть процесса выделенного сервиса (R2.5.1):
// служебный слушатель и порядок запуска и остановки. Шаблон cmd/<service>
// собирает модуль и передаёт его сюда: то, что отличает сервис, — его
// порты и обработчики, порядок остановки один на все сервисы.
package svc

import (
	"context"
	"log/slog"
	"net/http"

	"golang.org/x/sync/errgroup"

	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/otel"
)

// Worker — фоновый компонент сервиса: шина, очередь заданий.
type Worker interface {
	Run(ctx context.Context) error
}

// App — собранный процесс сервиса.
type App struct {
	Logger  *slog.Logger
	Health  *httpx.Health
	Ops     *httpx.Server
	GRPC    *grpcx.Server
	Workers []Worker
	// Listeners — слушатели клиентов кроме gRPC (R2.5.6: клиентский API и
	// консоль поддержки Gateway): останавливаются вместе с gRPC, до
	// служебного слушателя.
	Listeners []Listener
}

// Listener — слушатель клиентов: принимает запросы до отмены ctx, затем
// дожидается запросов в полёте (httpx.Server).
type Listener interface {
	Serve(ctx context.Context) error
}

// NewOps — служебный слушатель сервиса: зонды и метрики (http.ops_addr).
// Без hook брокера и вебхуков монолита: их обслуживает тот, чья это
// граница.
func NewOps(cfg config.Config, tel *otel.Telemetry, health *httpx.Health) *httpx.Server {
	return NewOpsWith(cfg, tel, health, nil)
}

// Route — маршрут границы сервиса на служебном слушателе: вебхук, который
// вызывает инфраструктура кластера, а не клиент (R2.5.4: вебхук
// присутствия брокера у Device Runtime).
type Route struct {
	Pattern string
	Handler http.Handler
}

// NewOpsWith — NewOps с маршрутами routes.
func NewOpsWith(cfg config.Config, tel *otel.Telemetry, health *httpx.Health, routes []Route) *httpx.Server {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.Liveness())
	mux.Handle("GET /readyz", health.Readiness())
	mux.Handle("GET /metrics", tel.MetricsHandler())
	for _, r := range routes {
		mux.Handle(r.Pattern, r.Handler)
	}
	if err := health.Instrument(tel.MeterProvider); err != nil {
		tel.Logger.Warn("метрика доступности зависимостей не зарегистрирована", "err", err)
	}
	return httpx.NewServer("ops", cfg.HTTP.OpsAddr, mux, cfg.HTTP, tel.Logger)
}

// Run выполняет сервис до отмены ctx или до отказа любого компонента.
//
// Порядок остановки тот же, что у монолита: снимается готовность (и
// сервис здоровья gRPC), обработчики дорабатывают, gRPC-сервер и
// слушатели клиентов дожидаются вызовов в полёте, служебный слушатель
// останавливается последним.
//
// Готовность — только после того, как слушатель gRPC занял порт: иначе
// зонд отвечал бы 200 раньше, чем сервис принимает вызовы, а при отказе
// bind — до выхода процесса (R2.5.5). Отказ bind завершает Run ошибкой.
func (a *App) Run(ctx context.Context) error {
	a.Health.AddStartup("grpc", a.GRPC.Listening())
	g, gctx := errgroup.WithContext(ctx)

	opsCtx, stopOps := context.WithCancel(context.WithoutCancel(ctx))
	defer stopOps()
	g.Go(func() error { return a.Ops.Serve(opsCtx) })

	g.Go(func() error {
		<-gctx.Done()
		a.Health.SetShuttingDown()
		return nil
	})

	for _, w := range a.Workers {
		g.Go(func() error { return w.Run(gctx) })
	}

	business, bctx := errgroup.WithContext(gctx)
	business.Go(func() error { return a.GRPC.Serve(bctx) })
	for _, l := range a.Listeners {
		business.Go(func() error { return l.Serve(bctx) })
	}
	g.Go(func() error {
		err := business.Wait()
		stopOps()
		return err
	})

	err := g.Wait()
	if err == nil {
		a.Logger.InfoContext(ctx, "сервис остановлен")
	}
	return err
}
