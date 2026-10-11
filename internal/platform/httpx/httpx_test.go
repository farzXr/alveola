package httpx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/otel"
)

func newRequest(t *testing.T, method, target string) *http.Request {
	t.Helper()
	return httptest.NewRequestWithContext(t.Context(), method, target, http.NoBody)
}

func tag(name string, trace *[]string) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*trace = append(*trace, name)
			next.ServeHTTP(w, r)
		})
	}
}

func TestChain_OrderOfExecution(t *testing.T) {
	t.Parallel()
	var got []string
	h := Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		got = append(got, "handler")
	}), tag("first", &got), tag("second", &got))

	h.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodGet, "/"))
	assert.Equal(t, []string{"first", "second", "handler"}, got, "первый в списке — внешний")
}

func TestRouter_GroupPrefixAndMiddleware(t *testing.T) {
	t.Parallel()
	var got []string
	mux := http.NewServeMux()
	api := NewRouter(mux).Group("/api/v1", tag("api", &got))
	orgs := api.Group("/organizations/{orgId}", tag("org", &got))
	orgs.HandleFunc("GET /devices/{id}", func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Pattern+" "+r.PathValue("orgId")+" "+r.PathValue("id"))
	})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, newRequest(t, http.MethodGet, "/api/v1/organizations/o1/devices/d1"))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"api", "org", "GET /api/v1/organizations/{orgId}/devices/{id} o1 d1"}, got)

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, newRequest(t, http.MethodPost, "/api/v1/organizations/o1/devices/d1"))
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code, "405 даёт сам ServeMux")
	assert.Equal(t, "GET, HEAD", rec.Header().Get("Allow"))
}

func TestRequestID(t *testing.T) {
	t.Parallel()
	var seen string
	h := RequestID()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = RequestIDFromContext(r.Context())
	}))

	cases := []struct {
		name     string
		incoming string
		keep     bool
	}{
		{"нет заголовка — порождается", "", false},
		{"корректный принимается", "lb-7f3a:42", true},
		{"недопустимые символы — заменяется", "id\nс переводом строки", false},
		{"слишком длинный — заменяется", strings.Repeat("a", maxRequestIDLen+1), false},
	}
	for _, tc := range cases {
		r := newRequest(t, http.MethodGet, "/")
		if tc.incoming != "" {
			r.Header.Set(HeaderRequestID, tc.incoming)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		require.NotEmpty(t, seen, tc.name)
		assert.Equal(t, seen, rec.Header().Get(HeaderRequestID), tc.name)
		if tc.keep {
			assert.Equal(t, tc.incoming, seen, tc.name)
		} else {
			assert.NotEqual(t, tc.incoming, seen, tc.name)
			assert.Len(t, seen, 36, "%s: UUID", tc.name)
		}
	}
	assert.Empty(t, RequestIDFromContext(context.Background()))
}

// recordingWriter — ProblemWriter теста: запоминает ошибку и пишет код
// её вида.
type recordingWriter struct{ err error }

func (p *recordingWriter) Write(w http.ResponseWriter, _ *http.Request, err error) {
	p.err = err
	w.WriteHeader(apperr.KindOf(err).HTTPStatus())
}

func TestRecoverer_PanicBecomesInternal(t *testing.T) {
	t.Parallel()
	var logBuf bytes.Buffer
	pw := &recordingWriter{}
	h := Recoverer(pw, slog.New(slog.NewJSONHandler(&logBuf, nil)))(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("сбой") }))

	rec := httptest.NewRecorder()
	require.NotPanics(t, func() { h.ServeHTTP(rec, newRequest(t, http.MethodGet, "/")) })
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, apperr.Internal, apperr.KindOf(pw.err))
	assert.Contains(t, logBuf.String(), "паника в обработчике HTTP")
	assert.Contains(t, logBuf.String(), `"panic":"сбой"`)
	assert.Contains(t, logBuf.String(), "TestRecoverer_PanicBecomesInternal", "стек вызова в журнале")
}

func TestRecoverer_ErrAbortHandlerPassesThrough(t *testing.T) {
	t.Parallel()
	h := Recoverer(&recordingWriter{}, slog.New(slog.NewTextHandler(io.Discard, nil)))(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	assert.PanicsWithError(t, http.ErrAbortHandler.Error(), func() {
		h.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodGet, "/"))
	})
}

func TestClientIP(t *testing.T) {
	t.Parallel()
	trusted, err := ParseTrustedProxies([]string{"10.0.0.0/8", " 192.168.1.0/24 "})
	require.NoError(t, err)

	cases := []struct {
		name   string
		remote string
		xff    []string
		want   string
	}{
		{"без прокси — адрес соединения", "203.0.113.5:4000", nil, "203.0.113.5"},
		{"недоверенный источник — XFF игнорируется", "203.0.113.5:4000", []string{"1.2.3.4"}, "203.0.113.5"},
		{"от балансировщика — последний недоверенный", "10.0.0.2:80", []string{"198.51.100.7"}, "198.51.100.7"},
		{"подделка слева не принимается", "10.0.0.2:80", []string{"6.6.6.6, 198.51.100.7, 10.1.1.1"}, "198.51.100.7"},
		{"несколько заголовков", "10.0.0.2:80", []string{"6.6.6.6", "198.51.100.7"}, "198.51.100.7"},
		{"мусор останавливает разбор", "10.0.0.2:80", []string{"198.51.100.7, мусор, 192.168.1.9"}, "192.168.1.9"},
		{"IPv4 в IPv6", "[::ffff:10.0.0.2]:80", []string{"198.51.100.7"}, "198.51.100.7"},
	}
	for _, tc := range cases {
		var got netip.Addr
		h := ClientIP(trusted)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got, _ = ClientIPFromContext(r.Context())
		}))
		r := newRequest(t, http.MethodGet, "/")
		r.RemoteAddr = tc.remote
		for _, v := range tc.xff {
			r.Header.Add(HeaderForwardedFor, v)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		assert.Equal(t, tc.want, got.String(), tc.name)
	}

	_, err = ParseTrustedProxies([]string{"10.0.0.1"})
	assert.Error(t, err, "адрес без маски — не сеть")
}

// stack — цепочка middleware Gateway в порядке 00-conventions.md,
// раздел 14, с одним маршрутом и промежуточным middleware, меняющим
// контекст (как аутентификация).
func stack(t *testing.T, tel *otel.Telemetry, pw ProblemWriter, handler http.HandlerFunc) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/devices/{id}", handler)
	type authKey struct{}
	auth := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authKey{}, "user")))
		})
	}
	return Chain(mux,
		Recoverer(pw, tel.Logger),
		RequestID(),
		Trace(mux, tel),
		AccessLog(tel.Logger),
		auth,
	)
}

func newTelemetry(t *testing.T) (*otel.Telemetry, *tracetest.InMemoryExporter, *bytes.Buffer) {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	var buf bytes.Buffer
	tel, cleanup, err := otel.New(t.Context(), config.Config{
		App:  config.App{Env: "dev", InstanceID: "test"},
		Log:  config.Log{Level: "debug", Format: "json"},
		OTel: config.OTel{ServiceName: "alveola", SampleRatio: 1},
	}, otel.WithSpanExporter(exp), otel.WithLogOutput(&buf))
	require.NoError(t, err)
	t.Cleanup(cleanup)
	return tel, exp, &buf
}

func logRecords(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(buf)
	for sc.Scan() {
		var rec map[string]any
		require.NoError(t, json.Unmarshal(sc.Bytes(), &rec))
		out = append(out, rec)
	}
	return out
}

// Результат задачи R0.2.2: запрос порождает трассу и записи журнала с
// одним trace_id; имя спана и метка метрики — из шаблона маршрута.
func TestStack_TraceAndLogShareTraceID(t *testing.T) {
	t.Parallel()
	tel, exp, buf := newTelemetry(t)
	h := stack(t, tel, &recordingWriter{}, func(w http.ResponseWriter, r *http.Request) {
		tel.Logger.InfoContext(r.Context(), "чтение устройства")
		w.WriteHeader(http.StatusOK)
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newRequest(t, http.MethodGet, "/api/v1/devices/0198d1c2-7e5f?token=abc"))
	require.Equal(t, http.StatusOK, rec.Code)

	spans := exp.GetSpans()
	require.Len(t, spans, 1)
	span := spans[0]
	assert.Equal(t, "GET /api/v1/devices/{id}", span.Name, "имя спана из r.Pattern")
	traceID := span.SpanContext.TraceID().String()

	recs := logRecords(t, buf)
	require.Len(t, recs, 2, "запись обработчика и запись AccessLog")
	for _, rec := range recs {
		assert.Equal(t, traceID, rec[otel.KeyTraceID], "trace_id записи %q", rec["msg"])
		assert.Equal(t, rec["request_id"], recs[0]["request_id"])
	}
	access := recs[1]
	assert.Equal(t, "запрос HTTP", access["msg"])
	assert.Equal(t, "GET /api/v1/devices/{id}", access["route"])
	assert.InDelta(t, 200, access["status"], 0)
	assert.NotContains(t, buf.String(), "0198d1c2", "фактический путь в журнал не попадает")
	assert.NotContains(t, buf.String(), "token=abc", "строка запроса в журнал не попадает")

	metrics := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(metrics, newRequest(t, http.MethodGet, "/metrics"))
	body := metrics.Body.String()
	assert.Contains(t, body, "http_server_request_duration_seconds")
	assert.Contains(t, body, `http_route="/api/v1/devices/{id}"`, "метка маршрута — шаблон")
	assert.NotContains(t, body, "0198d1c2", "идентификатор в метках метрик не появляется")
}

// Паника: спан помечен ошибкой (иначе tail sampling его не сохранит),
// ответ — 500 через ProblemWriter.
func TestStack_PanicMarksSpanError(t *testing.T) {
	t.Parallel()
	tel, exp, _ := newTelemetry(t)
	pw := &recordingWriter{}
	h := stack(t, tel, pw, func(http.ResponseWriter, *http.Request) { panic(errors.New("сбой")) })

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newRequest(t, http.MethodGet, "/api/v1/devices/1"))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, apperr.Internal, apperr.KindOf(pw.err))

	spans := exp.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, codes.Error, spans[0].Status.Code)
}

func TestStack_UnmatchedRoute(t *testing.T) {
	t.Parallel()
	tel, exp, buf := newTelemetry(t)
	h := stack(t, tel, &recordingWriter{}, func(http.ResponseWriter, *http.Request) {})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newRequest(t, http.MethodGet, "/nope/42"))
	assert.Equal(t, http.StatusNotFound, rec.Code)

	spans := exp.GetSpans()
	require.Len(t, spans, 1)
	assert.Equal(t, "GET", spans[0].Name, "без маршрута — только метод, без пути")
	assert.Contains(t, buf.String(), `"route":"unmatched"`)
}
