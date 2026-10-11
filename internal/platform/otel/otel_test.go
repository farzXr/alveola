package otel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"alveola/internal/platform/config"
)

func testConfig() config.Config {
	return config.Config{
		App:  config.App{Env: "dev", InstanceID: "test-1"},
		Log:  config.Log{Level: "info", Format: "json"},
		OTel: config.OTel{ServiceName: "alveola", SampleRatio: 1},
	}
}

// records разбирает журнал в формате JSON: по объекту на строку.
func records(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(buf)
	for sc.Scan() {
		var rec map[string]any
		require.NoError(t, json.Unmarshal(sc.Bytes(), &rec), sc.Text())
		out = append(out, rec)
	}
	return out
}

func newTelemetry(t *testing.T, cfg config.Config, opts ...Option) (*Telemetry, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	tel, cleanup, err := New(t.Context(), cfg, append(opts, WithLogOutput(&buf))...)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	return tel, &buf
}

// Без otel.endpoint трассировка не ведётся: спаны не записываются, и в
// журнале нет trace_id.
func TestNew_WithoutEndpointTracingIsNoop(t *testing.T) {
	t.Parallel()
	tel, buf := newTelemetry(t, testConfig())

	ctx, span := tel.Tracer("test").Start(t.Context(), "op")
	defer span.End()
	assert.False(t, span.SpanContext().IsValid(), "no-op провайдер не создаёт контекст трассы")

	tel.Logger.InfoContext(ctx, "событие")
	recs := records(t, buf)
	require.Len(t, recs, 1)
	assert.NotContains(t, recs[0], KeyTraceID)
	assert.Equal(t, "событие", recs[0]["msg"])
}

// Запись журнала получает trace_id и span_id текущего спана и сквозные
// значения из контекста (00-conventions.md, раздел 9).
func TestLogger_EnrichedFromContext(t *testing.T) {
	t.Parallel()
	exp := tracetest.NewInMemoryExporter()
	tel, buf := newTelemetry(t, testConfig(), WithSpanExporter(exp))

	tenant, user, device := uuid.New(), uuid.New(), uuid.New()
	ctx, span := tel.Tracer("test").Start(t.Context(), "op")
	ctx = WithTenantID(ctx, tenant)
	ctx = WithUserID(ctx, user)
	ctx = WithDeviceID(ctx, device)
	tel.Logger.InfoContext(ctx, "показание принято")
	span.End()

	recs := records(t, buf)
	require.Len(t, recs, 1)
	rec := recs[0]
	sc := span.SpanContext()
	assert.Equal(t, sc.TraceID().String(), rec[KeyTraceID])
	assert.Equal(t, sc.SpanID().String(), rec[KeySpanID])
	assert.Equal(t, tenant.String(), rec[KeyTenantID])
	assert.Equal(t, user.String(), rec[KeyUserID])
	assert.Equal(t, device.String(), rec[KeyDeviceID])

	spans := exp.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, sc.TraceID(), spans[0].SpanContext.TraceID(), "спан экспортирован")
}

func TestLogger_Level(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.Log.Level = "warn"
	tel, buf := newTelemetry(t, cfg)

	tel.Logger.Info("не пишется")
	tel.Logger.Warn("пишется")
	recs := records(t, buf)
	require.Len(t, recs, 1)
	assert.Equal(t, "пишется", recs[0]["msg"])
}

func TestLogger_TextFormat(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.Log.Format = "text"
	tel, buf := newTelemetry(t, cfg)

	tel.Logger.Info("старт", "addr", ":8000")
	assert.Contains(t, buf.String(), `msg=старт addr=:8000`)
}

func TestWithLogAttrs_ReplacesSameKey(t *testing.T) {
	t.Parallel()
	first, second := uuid.New(), uuid.New()
	ctx := WithTenantID(context.Background(), first)
	ctx = WithLogAttrs(ctx, slog.String("request_id", "r-1"))
	ctx = WithTenantID(ctx, second)

	attrs := LogAttrs(ctx)
	require.Len(t, attrs, 2, "повторная установка не добавляет второе поле")
	byKey := map[string]string{}
	for _, a := range attrs {
		byKey[a.Key] = a.Value.String()
	}
	assert.Equal(t, second.String(), byKey[KeyTenantID])
	assert.Equal(t, "r-1", byKey["request_id"])
	assert.Empty(t, LogAttrs(context.Background()))
}

// Метрики SDK OpenTelemetry отдаются в формате Prometheus вместе с
// метриками среды Go и процесса.
func TestMetricsHandler(t *testing.T) {
	t.Parallel()
	tel, _ := newTelemetry(t, testConfig())

	counter, err := tel.Meter("alveola/test").Int64Counter("alveola_platform_test_events_total")
	require.NoError(t, err)
	counter.Add(t.Context(), 3)

	rec := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()

	assert.Contains(t, body, "alveola_platform_test_events_total{")
	assert.NotContains(t, body, "_total_total", "суффикс _total не удваивается")
	assert.Contains(t, body, "go_goroutines ")
	assert.Contains(t, body, `service_name="alveola"`, "атрибуты ресурса — в target_info")
}

// Недоступный Collector не мешает ни старту, ни остановке: соединение
// устанавливается лениво, а сброс буферов ограничен shutdownTimeout.
func TestNew_UnreachableCollector(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.OTel.Endpoint = "http://127.0.0.1:1"

	tel, cleanup, err := New(t.Context(), cfg, WithLogOutput(io.Discard))
	require.NoError(t, err)

	_, span := tel.Tracer("test").Start(t.Context(), "op")
	assert.True(t, span.SpanContext().IsValid(), "при заданном endpoint трассировка ведётся")
	span.End()
	tel.Logger.Info("уходит в буфер экспортёра журнала")

	start := time.Now()
	cleanup()
	assert.Less(t, time.Since(start), shutdownTimeout+2*time.Second)
}

// Ключи журнала — snake_case на английском (00-conventions.md, раздел 13).
func TestKeysAreSnakeCase(t *testing.T) {
	t.Parallel()
	for _, k := range []string{KeyTraceID, KeySpanID, KeyTenantID, KeyUserID, KeyDeviceID} {
		assert.Equal(t, strings.ToLower(k), k)
		assert.NotContains(t, k, "-")
	}
}
