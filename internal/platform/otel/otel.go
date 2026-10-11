package otel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/bridges/otelslog"
	otelapi "go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"alveola/internal/platform/config"
)

// instrumentationName — имя области инструментирования для журналов и
// метрик платформы.
const instrumentationName = "alveola"

// shutdownTimeout ограничивает сброс буферов экспортёров при остановке:
// недоступный Collector не должен задерживать завершение процесса
// дольше, чем позволяет terminationGracePeriodSeconds.
const shutdownTimeout = 5 * time.Second

// Telemetry — провайдеры наблюдаемости процесса.
type Telemetry struct {
	// Logger — журнал процесса с обогащением из контекста.
	Logger *slog.Logger
	// TracerProvider — SDK при включённом экспорте, иначе no-op.
	TracerProvider trace.TracerProvider
	// MeterProvider — SDK с экспортёром Prometheus.
	MeterProvider metric.MeterProvider
	// Propagator — W3C Trace Context и Baggage: контекст трассы
	// переживает HTTP-границу и (в следующих задачах) границу шины.
	Propagator propagation.TextMapPropagator

	metrics http.Handler
}

// MetricsHandler отдаёт метрики в формате Prometheus (OpenMetrics, с
// exemplar) — для служебного слушателя http.ops_addr.
func (t *Telemetry) MetricsHandler() http.Handler { return t.metrics }

// Tracer возвращает трассировщик области name (обычно — путь пакета).
func (t *Telemetry) Tracer(name string) trace.Tracer { return t.TracerProvider.Tracer(name) }

// Meter возвращает измеритель области name.
func (t *Telemetry) Meter(name string) metric.Meter { return t.MeterProvider.Meter(name) }

// SetGlobal делает провайдеры глобальными: библиотеки инструментирования
// (otelhttp без явных параметров, otelpgx, river) берут их оттуда, а
// slog.Default — журнал процесса. Вызывается один раз при старте в
// cmd/alveola; тесты его не вызывают и выполняются параллельно.
func (t *Telemetry) SetGlobal() {
	otelapi.SetTracerProvider(t.TracerProvider)
	otelapi.SetMeterProvider(t.MeterProvider)
	otelapi.SetTextMapPropagator(t.Propagator)
	logger := t.Logger
	otelapi.SetErrorHandler(otelapi.ErrorHandlerFunc(func(err error) {
		logger.Warn("ошибка OpenTelemetry", "err", err)
	}))
	slog.SetDefault(t.Logger)
}

// Option — необязательный параметр New.
type Option func(*options)

type options struct {
	version      string
	logOutput    io.Writer
	spanExporter sdktrace.SpanExporter
}

// WithServiceVersion задаёт атрибут service.version (версия сборки).
func WithServiceVersion(v string) Option { return func(o *options) { o.version = v } }

// WithLogOutput направляет журнал в w вместо stdout (тесты).
func WithLogOutput(w io.Writer) Option { return func(o *options) { o.logOutput = w } }

// WithSpanExporter включает SDK трассировки с синхронным экспортом в e
// независимо от otel.endpoint (тесты: tracetest.InMemoryExporter).
func WithSpanExporter(e sdktrace.SpanExporter) Option {
	return func(o *options) { o.spanExporter = e }
}

// New создаёт провайдеры по конфигурации. Возвращаемая функция
// останавливает их, сбрасывая буферы экспортёров; её вызывает cleanup
// Wire-инжектора.
func New(ctx context.Context, cfg config.Config, opts ...Option) (*Telemetry, func(), error) {
	o := options{version: "dev", logOutput: os.Stdout}
	for _, opt := range opts {
		opt(&o)
	}

	res, err := resource.Merge(resource.Default(), resource.NewWithAttributes(semconv.SchemaURL,
		semconv.ServiceName(cfg.OTel.ServiceName),
		semconv.ServiceVersion(o.version),
		semconv.ServiceInstanceID(cfg.App.InstanceID),
		semconv.DeploymentEnvironmentNameKey.String(cfg.App.Env),
	))
	if err != nil {
		return nil, nil, fmt.Errorf("ресурс OpenTelemetry: %w", err)
	}

	var shutdowns []func(context.Context) error

	tp, tpShutdown, err := newTracerProvider(ctx, cfg.OTel, res, o.spanExporter)
	if err != nil {
		return nil, nil, err
	}
	if tpShutdown != nil {
		shutdowns = append(shutdowns, tpShutdown)
	}

	mp, metrics, err := newMeterProvider(res)
	if err != nil {
		return nil, nil, err
	}
	shutdowns = append(shutdowns, mp.Shutdown)

	logger, lpShutdown, err := newLogger(ctx, cfg, res, o.logOutput)
	if err != nil {
		return nil, nil, err
	}
	if lpShutdown != nil {
		shutdowns = append(shutdowns, lpShutdown)
	}

	t := &Telemetry{
		Logger:         logger,
		TracerProvider: tp,
		MeterProvider:  mp,
		Propagator: propagation.NewCompositeTextMapPropagator(
			propagation.TraceContext{}, propagation.Baggage{},
		),
		metrics: metrics,
	}

	cleanup := func() {
		// Контекст запуска к этому моменту обычно отменён (SIGTERM), а
		// сброс буферов должен состояться: отдельный контекст с пределом.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		var errs []error
		for i := len(shutdowns) - 1; i >= 0; i-- {
			errs = append(errs, shutdowns[i](sctx))
		}
		if err := errors.Join(errs...); err != nil {
			// Журнал через otelslog к этому моменту закрыт; stdout-часть
			// по-прежнему работает.
			logger.Warn("остановка OpenTelemetry", "err", err)
		}
	}
	return t, cleanup, nil
}

// newTracerProvider — SDK с экспортом OTLP/gRPC при непустом endpoint,
// иначе no-op: без Collector спаны некуда отправлять, а их создание
// стоит памяти и процессора на каждом запросе.
func newTracerProvider(ctx context.Context, cfg config.OTel, res *resource.Resource, testExporter sdktrace.SpanExporter) (trace.TracerProvider, func(context.Context) error, error) {
	// ParentBased: решение вызывающей стороны (заголовок traceparent)
	// соблюдается; корневые трассы — с долей sample_ratio (по умолчанию
	// все, решение о хранении — tail sampling в Collector).
	sampler := sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio))

	switch {
	case testExporter != nil:
		tp := sdktrace.NewTracerProvider(
			sdktrace.WithResource(res),
			sdktrace.WithSampler(sampler),
			sdktrace.WithSyncer(testExporter),
		)
		return tp, tp.Shutdown, nil
	case cfg.Endpoint != "":
		// Соединение устанавливается лениво: недоступный Collector не
		// мешает старту, спаны копятся в буфере пакетного процессора.
		exp, err := otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(cfg.Endpoint))
		if err != nil {
			return nil, nil, fmt.Errorf("экспортёр трасс OTLP: %w", err)
		}
		tp := sdktrace.NewTracerProvider(
			sdktrace.WithResource(res),
			sdktrace.WithSampler(sampler),
			sdktrace.WithBatcher(exp),
		)
		return tp, tp.Shutdown, nil
	default:
		return noop.NewTracerProvider(), nil, nil
	}
}

// newMeterProvider — SDK метрик с экспортёром Prometheus и собственным
// реестром (не глобальным prometheus.DefaultRegisterer: тесты создают
// несколько провайдеров параллельно).
//
// Почему Prometheus pull, а не OTLP push: соответствие SLO измеряется
// гистограммами Prometheus (13a, раздел 7, правило 1; 07-slo-catalog.md),
// правила оповещений и Argo Rollouts читают Prometheus. Экспорт тех же
// метрик ещё и в Collector дал бы два источника одних рядов.
func newMeterProvider(res *resource.Resource) (*sdkmetric.MeterProvider, http.Handler, error) {
	reg := prometheus.NewRegistry()
	if err := reg.Register(collectors.NewGoCollector()); err != nil {
		return nil, nil, fmt.Errorf("метрики среды Go: %w", err)
	}
	if err := reg.Register(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{})); err != nil {
		return nil, nil, fmt.Errorf("метрики процесса: %w", err)
	}
	exp, err := otelprom.New(otelprom.WithRegisterer(reg))
	if err != nil {
		return nil, nil, fmt.Errorf("экспортёр Prometheus: %w", err)
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(exp))
	handler := promhttp.HandlerFor(reg, promhttp.HandlerOpts{
		// OpenMetrics нужен для exemplar: переход от точки на графике
		// латентности к трассе в Tempo (13a, раздел 7).
		EnableOpenMetrics: true,
	})
	return mp, handler, nil
}

// newLogger — журнал в stdout (JSON или текст) и, при непустом endpoint,
// в Collector через мост otelslog.
func newLogger(ctx context.Context, cfg config.Config, res *resource.Resource, out io.Writer) (*slog.Logger, func(context.Context) error, error) {
	level := new(slog.LevelVar)
	level.Set(cfg.Log.SlogLevel())

	hopts := &slog.HandlerOptions{Level: level}
	var handler slog.Handler
	if cfg.Log.Format == "text" {
		handler = slog.NewTextHandler(out, hopts)
	} else {
		handler = slog.NewJSONHandler(out, hopts)
	}

	var shutdown func(context.Context) error
	if cfg.OTel.Endpoint != "" {
		exp, err := otlploggrpc.New(ctx, otlploggrpc.WithEndpointURL(cfg.OTel.Endpoint))
		if err != nil {
			return nil, nil, fmt.Errorf("экспортёр журнала OTLP: %w", err)
		}
		lp := sdklog.NewLoggerProvider(
			sdklog.WithResource(res),
			sdklog.WithProcessor(sdklog.NewBatchProcessor(exp)),
		)
		shutdown = lp.Shutdown
		bridge := otelslog.NewHandler(instrumentationName, otelslog.WithLoggerProvider(lp))
		handler = slog.NewMultiHandler(handler, levelHandler{level: level, next: bridge})
	}

	return slog.New(contextHandler{next: handler}), shutdown, nil
}
