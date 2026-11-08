package httpx

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
)

func httpConfig(shutdown time.Duration) config.HTTP {
	return config.HTTP{
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
		ShutdownTimeout:   shutdown,
	}
}

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// startServer запускает Serve в горутине и ждёт открытия слушателя.
func startServer(t *testing.T, ctx context.Context, h http.Handler, shutdown time.Duration) (*Server, <-chan error) {
	t.Helper()
	s := NewServer("test", "127.0.0.1:0", h, httpConfig(shutdown), discard)
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()
	select {
	case <-s.Listening():
	case err := <-done:
		t.Fatalf("слушатель не открылся: %v", err)
	}
	return s, done
}

// Запрос, начатый до остановки, завершается полностью, и его контекст
// не отменяется; новые соединения после начала остановки не принимаются.
func TestServer_GracefulShutdownCompletesInFlight(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	release := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		if err := r.Context().Err(); err != nil {
			http.Error(w, "контекст запроса отменён: "+err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "готово") //nolint:errcheck // тестовый обработчик
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, done := startServer(t, ctx, h, 10*time.Second)
	url := "http://" + s.Addr() + "/slow"

	type result struct {
		status int
		body   string
		err    error
	}
	got := make(chan result, 1)
	go func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, http.NoBody)
		if err != nil {
			got <- result{err: err}
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			got <- result{err: err}
			return
		}
		defer resp.Body.Close() //nolint:errcheck // тест
		b, err := io.ReadAll(resp.Body)
		got <- result{status: resp.StatusCode, body: string(b), err: err}
	}()

	<-entered
	cancel() // SIGTERM

	// Слушатель закрывается сразу: новое соединение отвергается, пока
	// старый запрос ещё выполняется.
	require.Eventually(t, func() bool {
		d := net.Dialer{Timeout: 100 * time.Millisecond}
		conn, err := d.DialContext(t.Context(), "tcp", s.Addr())
		if err != nil {
			return true
		}
		_ = conn.Close() //nolint:errcheck // тест
		return false
	}, 2*time.Second, 20*time.Millisecond, "новые соединения после начала остановки не принимаются")

	select {
	case err := <-done:
		t.Fatalf("Serve вернулся раньше, чем завершился запрос в полёте: %v", err)
	default:
	}

	close(release)
	r := <-got
	require.NoError(t, r.err)
	assert.Equal(t, http.StatusOK, r.status)
	assert.Equal(t, "готово", r.body)
	require.NoError(t, <-done, "корректная остановка")
}

// Запрос, не уложившийся в shutdown_timeout, обрывается, и Serve
// сообщает об этом ошибкой — потеря запроса не должна быть молчаливой.
func TestServer_ShutdownTimeoutIsReported(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-release
	})

	ctx, cancel := context.WithCancel(t.Context())
	s, done := startServer(t, ctx, h, 100*time.Millisecond)
	go func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+s.Addr()+"/", http.NoBody)
		if err != nil {
			return
		}
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close() //nolint:errcheck // тест
		}
	}()
	<-entered
	cancel()

	err := <-done
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(), "остановка слушателя test")
}

func TestServer_ListenErrorIsReturned(t *testing.T) {
	t.Parallel()
	busy, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer busy.Close() //nolint:errcheck // тест

	s := NewServer("test", busy.Addr().String(), http.NotFoundHandler(), httpConfig(time.Second), discard)
	err = s.Serve(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "слушатель test")
	assert.Empty(t, s.Addr())
}

func TestHealth(t *testing.T) {
	t.Parallel()
	h := NewHealth()
	get := func(handler http.Handler) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, newRequest(t, http.MethodGet, "/"))
		return rec
	}

	assert.Equal(t, http.StatusOK, get(h.Liveness()).Code)
	rec := get(h.Readiness())
	assert.Equal(t, http.StatusOK, rec.Code, "без проверок — готов")
	assert.JSONEq(t, `{"status":"ready"}`, rec.Body.String())

	h.AddCheck("postgres", func(context.Context) error { return nil })
	h.AddCheck("redis", func(context.Context) error {
		return errors.New("dial tcp 10.0.0.5:6379: пароль user=alveola")
	})
	rec = get(h.Readiness())
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.JSONEq(t, `{"status":"not_ready","checks":{"postgres":"ok","redis":"fail"}}`, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "10.0.0.5", "текст ошибки зависимости в ответ не попадает")

	h.SetShuttingDown()
	rec = get(h.Readiness())
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.JSONEq(t, `{"status":"shutting_down"}`, rec.Body.String())
	assert.Equal(t, http.StatusOK, get(h.Liveness()).Code, "живость при остановке сохраняется")
}

// Условие запуска (R2.5.5): до закрытия канала готовности нет, после —
// есть; в метрику доступности зависимостей условие не входит.
func TestHealth_Startup(t *testing.T) {
	t.Parallel()
	tel, _, _ := newTelemetry(t)
	h := NewHealth()
	listening := make(chan struct{})
	h.AddStartup("grpc", listening)
	require.NoError(t, h.Instrument(tel.MeterProvider))
	readyz := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.Readiness().ServeHTTP(rec, newRequest(t, http.MethodGet, "/readyz"))
		return rec
	}
	rec := readyz()
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.JSONEq(t, `{"status":"not_ready","checks":{"grpc":"starting"}}`, rec.Body.String())

	close(listening)
	rec = readyz()
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"status":"ready","checks":{"grpc":"ok"}}`, rec.Body.String())

	metrics := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(metrics, newRequest(t, http.MethodGet, "/metrics"))
	assert.NotContains(t, metrics.Body.String(), `dependency="grpc"`)
}

// countingListener считает принятые соединения: проверка, что обёртка
// WithListener стоит на пути соединений.
type countingListener struct {
	net.Listener
	accepted chan struct{}
}

func (l countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.accepted <- struct{}{}
	}
	return c, err
}

// WithTLS терминирует TLS на слушателе (r.TLS заполнен), WithListener
// оборачивает принятый слушатель до TLS (R1.1.2).
func TestServer_TLSAndListenerWrapper(t *testing.T) {
	t.Parallel()
	ts := httptest.NewUnstartedServer(nil) // источник самоподписанного сертификата httptest
	ts.StartTLS()
	cert := ts.TLS.Certificates[0]
	pool := ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs //nolint:errcheck,forcetypeassert // транспорт httptest
	ts.Close()

	accepted := make(chan struct{}, 4)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			http.Error(w, "нет TLS", http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "tls") //nolint:errcheck // тестовый обработчик
	})
	s := NewServer("tls", "127.0.0.1:0", h, httpConfig(time.Second), discard,
		WithTLS(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}),
		WithListener(func(l net.Listener) net.Listener { return countingListener{Listener: l, accepted: accepted} }))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()
	<-s.Listening()

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+s.Addr()+"/", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "tls", string(body))
	select {
	case <-accepted:
	default:
		t.Fatal("обёртка слушателя не вызвана")
	}
	cancel()
	require.NoError(t, <-done)
}
