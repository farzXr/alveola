package httpx

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Ряды HTTP, которые отдаёт otelhttp через Trace, и их метки — на них
// построены записи deploy/monitoring/prometheus/modules.rules.yaml, панели
// дашборда и оповещения AL-GW-* (R1.7.1); тот же перечень меток —
// OTELHTTP_LABELS в scripts/check-dashboards.py. Метод отделён от шаблона
// маршрута: http_route — путь без метода, метод — http_request_method.
// Обновление otelhttp, переименовавшее ряд или метку, роняет этот тест, а не
// молча опустошает панели.
func TestTrace_MetricLabels(t *testing.T) {
	t.Parallel()
	tel, _, _ := newTelemetry(t)
	h := stack(t, tel, &recordingWriter{}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	// Host с портом: otelhttp добавляет метку server_port (без порта в
	// Host её нет — так приходят запросы через балансировщик на 443).
	h.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodGet, "http://localhost:8000/api/v1/devices/0198d1c2"))

	rec := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(rec, newRequest(t, http.MethodGet, "/metrics"))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()

	for _, family := range []string{"http_server_request_duration_seconds", "http_server_request_body_size_bytes",
		"http_server_response_body_size_bytes"} {
		assert.Contains(t, body, "# TYPE "+family+" histogram", family)
	}

	// Значение метки само содержит фигурные скобки ({id}): метки — до «}»
	// вне кавычек.
	line := regexp.MustCompile(`(?m)^http_server_request_duration_seconds_count\{((?:[^"}]|"[^"]*")*)\}`).FindStringSubmatch(body)
	require.NotNil(t, line, "ряд числа запросов")
	labels := map[string]string{}
	for _, kv := range regexp.MustCompile(`(\w+)="([^"]*)"`).FindAllStringSubmatch(line[1], -1) {
		labels[kv[1]] = kv[2]
	}
	var keys []string
	for k := range labels {
		if !strings.HasPrefix(k, "otel_scope_") {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	assert.Equal(t, []string{"http_request_method", "http_response_status_code", "http_route",
		"network_protocol_name", "network_protocol_version", "server_address", "server_port", "url_scheme"}, keys)
	assert.Equal(t, "/api/v1/devices/{id}", labels["http_route"], "шаблон маршрута без метода")
	assert.Equal(t, "GET", labels["http_request_method"])
	assert.Equal(t, "503", labels["http_response_status_code"])
	assert.Equal(t, "8000", labels["server_port"])
}

// Результат задачи R2.6.1: точка гистограммы задержки несёт exemplar с
// trace_id и span_id спана запроса — по нему Grafana переходит от точки на
// графике к трассе в Tempo и к записям журнала в Loki (datasource
// prometheus, exemplarTraceIdDestinations в
// deploy/observability/values/grafana.yaml). Exemplar отдаётся только в
// формате OpenMetrics — его и запрашивает Prometheus с включённым
// exemplar-storage.
func TestTrace_ExemplarCarriesTraceID(t *testing.T) {
	t.Parallel()
	tel, exp, _ := newTelemetry(t)
	h := stack(t, tel, &recordingWriter{}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	h.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodGet, "/api/v1/devices/0198d1c2"))
	spans := exp.GetSpans()
	require.Len(t, spans, 1)
	traceID := spans[0].SpanContext.TraceID().String()
	spanID := spans[0].SpanContext.SpanID().String()

	req := newRequest(t, http.MethodGet, "/metrics")
	req.Header.Set("Accept", "application/openmetrics-text; version=1.0.0")
	rec := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Header().Get("Content-Type"), "application/openmetrics-text")

	// Строка ведра: http_server_request_duration_seconds_bucket{...} N # {span_id="…",trace_id="…"} V T
	re := regexp.MustCompile(`(?m)^http_server_request_duration_seconds_bucket\{.*\} \S+ # \{([^}]*)\}`)
	m := re.FindAllStringSubmatch(rec.Body.String(), -1)
	require.NotEmpty(t, m, "exemplar на ведре гистограммы задержки")
	ex := m[0][1]
	assert.Contains(t, ex, `trace_id="`+traceID+`"`)
	assert.Contains(t, ex, `span_id="`+spanID+`"`)

	// Без OpenMetrics (обычный text/plain) exemplar не отдаётся — формат
	// его не допускает; служебный слушатель обслуживает оба.
	plain := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(plain, newRequest(t, http.MethodGet, "/metrics"))
	assert.NotContains(t, plain.Body.String(), "trace_id=")
}
