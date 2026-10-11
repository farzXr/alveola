package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"alveola/internal/gateway/adapter/httpin/problem"
	"alveola/internal/platform/clock"
	"alveola/internal/platform/config"
	"alveola/internal/platform/crypto"
	"alveola/internal/platform/httpx"
	"alveola/internal/platform/msgbus"
	"alveola/internal/platform/msgbus/inproc"
	"alveola/internal/platform/otel"
	"alveola/internal/platform/pg"
)

// Провайдеры Wire. Граф собирается в wire.go (тег wireinject); здесь —
// функции, которые он связывает. Инжектор живёт в cmd/, а не в
// internal/: правила depguard запрещают любому пакету internal/ вне
// модуля импортировать его app и adapter, а связывать реализации портов
// с потребителями может только место, которое видит все модули
// (go-module-structure.md, раздел 2.2: «Wire связывает их в cmd/»).

// newTelemetry создаёт провайдеры наблюдаемости и делает их
// глобальными: библиотеки инструментирования берут их оттуда.
func newTelemetry(ctx context.Context, cfg config.Config) (*otel.Telemetry, func(), error) {
	tel, cleanup, err := otel.New(ctx, cfg, otel.WithServiceVersion(version))
	if err != nil {
		return nil, nil, err
	}
	tel.SetGlobal()
	return tel, cleanup, nil
}

// newPool открывает пул PostgreSQL и добавляет его в проверку
// готовности: без базы реплика не принимает запросы.
func newPool(ctx context.Context, cfg config.Config, health *httpx.Health) (*pg.Pool, func(), error) {
	pool, cleanup, err := pg.New(ctx, cfg.PG)
	if err != nil {
		return nil, nil, err
	}
	health.AddCheck("postgres", pool.Ping)
	return pool, cleanup, nil
}

func newLogger(tel *otel.Telemetry) *slog.Logger { return tel.Logger }

// newClock — системные часы (00-conventions.md, раздел 7).
func newClock() clock.Clock { return clock.System{} }

// newCipher — шифрование ключом платформы crypto.master_key (R0.2.10).
// Ключ обязателен для serve: без него процесс не собирается.
func newCipher(cfg config.Config) (*crypto.Cipher, error) { return crypto.FromConfig(cfg.Crypto) }

// newDeadLetters — очередь неразобранных сообщений platform.failed_messages
// (R0.2.10). Модули, обрабатывающие поток вне шины (приём телеметрии,
// R0.6.1), получают её как msgbus.DeadLetterSink.
func newDeadLetters(pool *pg.Pool, cipher *crypto.Cipher, clk clock.Clock) (*msgbus.FailedMessages, error) {
	return msgbus.NewFailedMessages(pool, cipher, clk, nil)
}

// newBus — внутрипроцессная шина событий (R0.2.9). Модули получают из неё
// публикатор своей исходящей таблицы (bus.Publisher(outbox.Table(...)))
// и регистрируют подписки (bus.Subscribe) в своих провайдерах — до
// запуска App.Run.
func newBus(pool *pg.Pool, clk clock.Clock, dlq *msgbus.FailedMessages, logger *slog.Logger) (*inproc.Bus, error) {
	return inproc.New(pool, clk, inproc.Options{DeadLetters: dlq, Logger: logger})
}

func newProblemWriter(logger *slog.Logger) httpx.ProblemWriter { return problem.New(logger) }

// apiStack — middleware клиентского слушателя и слушателя поддержки в
// порядке 00-conventions.md, раздел 14. Аутентификация и контекст
// организации добавляются задачами R0.2.13 и R0.4.x.
func apiStack(mux *http.ServeMux, cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter) (http.Handler, error) {
	trusted, err := httpx.ParseTrustedProxies(cfg.HTTP.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("http.trusted_proxies: %w", err)
	}
	return httpx.Chain(mux,
		httpx.Recoverer(pw, tel.Logger),
		httpx.RequestID(),
		httpx.ClientIP(trusted),
		httpx.Trace(mux, tel),
		httpx.AccessLog(tel.Logger),
	), nil
}

// newPublicServer — клиентский API и BFF. Маршруты /api/v1 регистрирует
// Gateway (R0.3.7); до этого слушатель отвечает 404 на любой путь.
func newPublicServer(cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter) (PublicServer, error) {
	mux := http.NewServeMux()
	h, err := apiStack(mux, cfg, tel, pw)
	if err != nil {
		return PublicServer{}, err
	}
	return PublicServer{httpx.NewServer("public", cfg.HTTP.Addr, h, cfg.HTTP, tel.Logger)}, nil
}

// newSupportServer — консоль поддержки (/support/**): отдельный
// слушатель и отдельный периметр с первого релиза (T-71). Маршруты —
// с R1.4.
func newSupportServer(cfg config.Config, tel *otel.Telemetry, pw httpx.ProblemWriter) (SupportServer, error) {
	mux := http.NewServeMux()
	h, err := apiStack(mux, cfg, tel, pw)
	if err != nil {
		return SupportServer{}, err
	}
	return SupportServer{httpx.NewServer("support", cfg.HTTP.SupportAddr, h, cfg.HTTP, tel.Logger)}, nil
}

// newOpsServer — зонды Kubernetes и метрики Prometheus. Без трассировки
// и журнала запросов: зонды приходят каждые несколько секунд и
// заполнили бы ими Tempo и Loki.
func newOpsServer(cfg config.Config, tel *otel.Telemetry, health *httpx.Health, pw httpx.ProblemWriter) OpsServer {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.Liveness())
	mux.Handle("GET /readyz", health.Readiness())
	mux.Handle("GET /metrics", tel.MetricsHandler())
	h := httpx.Chain(mux, httpx.Recoverer(pw, tel.Logger))
	return OpsServer{httpx.NewServer("ops", cfg.HTTP.OpsAddr, h, cfg.HTTP, tel.Logger)}
}
