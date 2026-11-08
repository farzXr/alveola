package grpcx

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	testgrpc "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
)

var testCfg = config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: 5 * time.Second, CallTimeout: 5 * time.Second}

// backend — тестовый контракт: поведение задаёт тест.
type backend struct {
	testgrpc.UnimplementedTestServiceServer
	empty func(ctx context.Context) error
	calls atomic.Int32
}

func (b *backend) EmptyCall(ctx context.Context, _ *testgrpc.Empty) (*testgrpc.Empty, error) {
	b.calls.Add(1)
	if b.empty != nil {
		if err := b.empty(ctx); err != nil {
			return nil, err
		}
	}
	return &testgrpc.Empty{}, nil
}

func (b *backend) UnaryCall(context.Context, *testgrpc.SimpleRequest) (*testgrpc.SimpleResponse, error) {
	b.calls.Add(1)
	return nil, status.Error(codes.Unavailable, "реплика перезапускается")
}

// start поднимает сервер и возвращает клиент.
func start(t *testing.T, b *backend, retry ...string) (testgrpc.TestServiceClient, *Server, context.CancelFunc, chan error) {
	t.Helper()
	s := NewServer(testCfg, slog.New(slog.DiscardHandler))
	testgrpc.RegisterTestServiceServer(s.Registrar(), b)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()
	<-s.Listening()
	t.Cleanup(cancel)
	conn, err := Dial(s.Addr(), testCfg, "grpc.testing.TestService", retry...)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })
	return testgrpc.NewTestServiceClient(conn), s, cancel, done
}

func TestError_RoundTrip(t *testing.T) {
	t.Parallel()
	reset := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	cases := map[string]error{
		"валидация": apperr.InvalidInput(apperr.Violation{Pointer: "/address", Detail: "неверный адрес", Code: "format"}),
		"пояснение": apperr.Explained(apperr.Conflict, errors.New("c"), "нельзя удалить"),
		"квота":     apperr.OverQuota(apperr.Quota{Limit: 3, Current: 3, Resource: "rules"}, errors.New("q"), "предел"),
		"частота":   apperr.Limited(apperr.RateLimit{Limit: 5, ResetAt: reset, RetryAfter: 30 * time.Second}, errors.New("r")),
		"окно":      apperr.TooWide(apperr.Window{AllowedResolution: "1h", MaxWindow: time.Hour}, errors.New("w"), "широко"),
		"ссылки":    apperr.Blocked([]apperr.Reference{{Type: "device", ID: "d-1"}}, errors.New("b"), "занято"),
		"версия":    apperr.New(apperr.PreconditionFailed, "версия"),
		"тариф":     apperr.New(apperr.PlanFeatureUnavailable, "тариф"),
		"организ":   apperr.New(apperr.TenantBlocked, "блокировка"),
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := FromStatus(ToStatus(want))
			assert.Equal(t, apperr.KindOf(want), apperr.KindOf(got))
			assert.Equal(t, apperr.DetailOf(want), apperr.DetailOf(got))
			assert.Equal(t, apperr.ViolationsOf(want), apperr.ViolationsOf(got))
			q, _ := apperr.QuotaOf(want)
			gq, _ := apperr.QuotaOf(got)
			assert.Equal(t, q, gq)
			r, _ := apperr.RateLimitOf(want)
			gr, _ := apperr.RateLimitOf(got)
			assert.True(t, r.ResetAt.Equal(gr.ResetAt))
			assert.Equal(t, r.RetryAfter, gr.RetryAfter)
			w, _ := apperr.WindowOf(want)
			gw, _ := apperr.WindowOf(got)
			assert.Equal(t, w, gw)
			refs, _ := apperr.ReferencesOf(want)
			grefs, _ := apperr.ReferencesOf(got)
			assert.Equal(t, refs, grefs)
		})
	}
}

// Причина внутренней ошибки и пояснения ненайденного ресурса не уходят
// вызывающему: у него они дошли бы до клиента.
func TestToStatus_HidesInternal(t *testing.T) {
	t.Parallel()
	st := status.Convert(ToStatus(errors.New("pg: пароль 12345 не подошёл")))
	assert.Equal(t, codes.Internal, st.Code())
	assert.NotContains(t, st.Message(), "12345")

	nf := FromStatus(ToStatus(apperr.Explained(apperr.NotFound, errors.New("n"), "устройство чужой организации")))
	assert.Equal(t, apperr.NotFound, apperr.KindOf(nf))
	assert.Empty(t, apperr.DetailOf(nf))
}

// Статус без ErrorInfo — сбой транспорта или ответ сетки, а не решение
// модуля: клиент получает 503 с повтором.
func TestFromStatus_TransportFailure(t *testing.T) {
	t.Parallel()
	for _, c := range []codes.Code{codes.Unavailable, codes.DeadlineExceeded, codes.PermissionDenied, codes.ResourceExhausted} {
		assert.Equal(t, apperr.Unavailable, apperr.KindOf(FromStatus(status.Error(c, "сеть"))), c.String())
	}
	assert.ErrorIs(t, FromStatus(status.Error(codes.Canceled, "x")), context.Canceled)
	assert.Equal(t, apperr.Internal, apperr.KindOf(FromStatus(status.Error(codes.Internal, "x"))))
}

func TestServer_TenantHeader(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	var seen uuid.UUID
	client, _, _, _ := start(t, &backend{empty: func(ctx context.Context) error {
		seen = TenantOf(ctx)
		return CheckTenant(ctx, id)
	}})

	_, err := client.EmptyCall(t.Context(), &testgrpc.Empty{})
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err), "нет заголовка")

	two := metadata.AppendToOutgoingContext(WithTenant(t.Context(), id), TenantHeader, uuid.NewString())
	_, err = client.EmptyCall(two, &testgrpc.Empty{})
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err), "два заголовка")

	_, err = client.EmptyCall(metadata.AppendToOutgoingContext(t.Context(), TenantHeader, "not-a-uuid"), &testgrpc.Empty{})
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err), "не UUID")

	_, err = client.EmptyCall(WithTenant(t.Context(), uuid.New()), &testgrpc.Empty{})
	assert.Equal(t, apperr.Forbidden, apperr.KindOf(err), "заголовок и тело расходятся")

	_, err = client.EmptyCall(WithTenant(t.Context(), id), &testgrpc.Empty{})
	require.NoError(t, err)
	assert.Equal(t, id, seen)
}

func TestServer_ExemptMethod(t *testing.T) {
	t.Parallel()
	s := NewServer(testCfg, slog.New(slog.DiscardHandler), WithoutTenant(testgrpc.TestService_EmptyCall_FullMethodName))
	testgrpc.RegisterTestServiceServer(s.Registrar(), &backend{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	conn, err := Dial(s.Addr(), testCfg, "grpc.testing.TestService")
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close()) }()
	_, err = testgrpc.NewTestServiceClient(conn).EmptyCall(t.Context(), &testgrpc.Empty{})
	assert.NoError(t, err)
}

func TestServer_PanicBecomesInternal(t *testing.T) {
	t.Parallel()
	client, _, _, _ := start(t, &backend{empty: func(context.Context) error { panic("секрет 777") }})
	_, err := client.EmptyCall(WithTenant(t.Context(), uuid.New()), &testgrpc.Empty{})
	assert.Equal(t, apperr.Internal, apperr.KindOf(err))
	assert.NotContains(t, err.Error(), "777")
}

func TestClient_ErrorKindCrossesWire(t *testing.T) {
	t.Parallel()
	client, _, _, _ := start(t, &backend{empty: func(context.Context) error {
		return apperr.Limited(apperr.RateLimit{Limit: 5, RetryAfter: time.Minute}, errors.New("часто"))
	}})
	_, err := client.EmptyCall(WithTenant(t.Context(), uuid.New()), &testgrpc.Empty{})
	assert.Equal(t, apperr.RateLimited, apperr.KindOf(err))
	r, ok := apperr.RateLimitOf(err)
	require.True(t, ok)
	assert.Equal(t, time.Minute, r.RetryAfter)
}

// Срока у контекста нет — вызов получает grpc.call_timeout: зависший
// сосед не держит запрос вызывающего дольше него.
func TestClient_DefaultDeadline(t *testing.T) {
	t.Parallel()
	cfg := testCfg
	cfg.CallTimeout = 50 * time.Millisecond
	s := NewServer(testCfg, slog.New(slog.DiscardHandler))
	testgrpc.RegisterTestServiceServer(s.Registrar(), &backend{empty: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	conn, err := Dial(s.Addr(), cfg, "grpc.testing.TestService")
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close()) }()
	begin := time.Now()
	_, err = testgrpc.NewTestServiceClient(conn).EmptyCall(WithTenant(t.Context(), uuid.New()), &testgrpc.Empty{})
	assert.Equal(t, apperr.Unavailable, apperr.KindOf(err))
	assert.Less(t, time.Since(begin), 3*time.Second)
}

// Повторяется только перечисленный метод: неидемпотентный вызов,
// оборвавшийся после исполнения, выполнился бы дважды.
func TestClient_RetryOnlyListed(t *testing.T) {
	t.Parallel()
	b := &backend{empty: func(context.Context) error { return status.Error(codes.Unavailable, "перезапуск") }}
	client, _, _, _ := start(t, b, "EmptyCall")
	id := WithTenant(t.Context(), uuid.New())

	_, err := client.EmptyCall(id, &testgrpc.Empty{})
	assert.Equal(t, apperr.Unavailable, apperr.KindOf(err))
	assert.Equal(t, int32(retryAttempts), b.calls.Load())

	b.calls.Store(0)
	_, err = client.UnaryCall(id, &testgrpc.SimpleRequest{})
	assert.Equal(t, apperr.Unavailable, apperr.KindOf(err))
	assert.Equal(t, int32(1), b.calls.Load())
}

// Нет сервера — запуск вызывающего не падает, вызов отвечает Unavailable.
func TestClient_LazyConnection(t *testing.T) {
	t.Parallel()
	conn, err := Dial("127.0.0.1:1", testCfg, "grpc.testing.TestService")
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close()) }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = testgrpc.NewTestServiceClient(conn).EmptyCall(WithTenant(ctx, uuid.New()), &testgrpc.Empty{})
	assert.Equal(t, apperr.Unavailable, apperr.KindOf(err))
}

// Сервис поднялся после неудачного вызова: клиент переподключается не
// позже потолка ожидания, а не через растущий до 120 с интервал по
// умолчанию (R2.5.5: 503 после перезапуска сервиса). Перед подъёмом
// клиент 10 с получает отказы: интервал по умолчанию к этому времени —
// около 6,5 с, наш — не больше 2,4 с.
func TestClient_ReconnectsWithinMaxDelay(t *testing.T) {
	t.Parallel()
	free, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := free.Addr().String()
	require.NoError(t, free.Close())
	conn, err := Dial(addr, testCfg, "grpc.testing.TestService")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })
	client := testgrpc.NewTestServiceClient(conn)
	call := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := client.EmptyCall(WithTenant(ctx, uuid.New()), &testgrpc.Empty{})
		return err
	}
	require.Equal(t, apperr.Unavailable, apperr.KindOf(call()))
	time.Sleep(10 * time.Second)

	s := NewServer(config.GRPC{Addr: addr, ShutdownTimeout: time.Second}, slog.New(slog.DiscardHandler))
	testgrpc.RegisterTestServiceServer(s.Registrar(), &backend{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()
	t.Cleanup(func() { cancel(); assert.NoError(t, <-done) })
	<-s.Listening()

	time.Sleep(time.Duration(float64(reconnectMax)*(1+reconnectJitter)) + 500*time.Millisecond)
	require.NoError(t, call(), "клиент не переподключился за потолок ожидания")
}

// Остановка дожидается вызова в полёте, и его ответ доходит.
func TestServer_GracefulShutdown(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	client, _, stop, done := start(t, &backend{empty: func(context.Context) error {
		close(entered)
		<-release
		return nil
	}})
	result := make(chan error, 1)
	go func() {
		_, err := client.EmptyCall(WithTenant(context.Background(), uuid.New()), &testgrpc.Empty{})
		result <- err
	}()
	<-entered
	stop()
	select {
	case err := <-done:
		t.Fatalf("сервер остановился раньше вызова: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	require.NoError(t, <-result)
	require.NoError(t, <-done)
}

// Без grpc.addr слушателя нет: монолит без выделенных сервисов.
func TestServer_DisabledWithoutAddr(t *testing.T) {
	t.Parallel()
	s := NewServer(config.GRPC{ShutdownTimeout: time.Second}, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.NoError(t, s.Serve(ctx))
	assert.Empty(t, s.Addr())
}

func TestHealth_ServingWithoutTenant(t *testing.T) {
	t.Parallel()
	s := NewServer(testCfg, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	conn, err := grpc.NewClient(s.Addr(), grpc.WithTransportCredentials(insecureCreds()))
	require.NoError(t, err)
	defer func() { assert.NoError(t, conn.Close()) }()
	resp, err := healthpb.NewHealthClient(conn).Check(t.Context(), &healthpb.HealthCheckRequest{})
	require.NoError(t, err)
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, resp.GetStatus())
}

func TestCall_Conversions(t *testing.T) {
	t.Parallel()
	assert.Nil(t, Timestamp(time.Time{}))
	assert.True(t, Time(nil).IsZero())
	now := time.Now().UTC()
	assert.True(t, now.Equal(Time(Timestamp(now))))
	assert.Empty(t, IDString(uuid.Nil))
	id, err := ParseID("")
	require.NoError(t, err)
	assert.Equal(t, uuid.Nil, id)
	_, err = ParseID("не-uuid")
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err))
	e := NewEnum(map[string]int{"A": 1})
	assert.Equal(t, 1, e.Wire("A"))
	assert.Equal(t, "A", e.Port(1))
	assert.Zero(t, e.Wire("B"), "неизвестное значение — нулевое")
	assert.NotNil(t, e.PortAll(nil))
}

func insecureCreds() credentials.TransportCredentials { return insecure.NewCredentials() }

// Без grpc.addr ждать слушателя нечего: Listening закрывается в начале
// Serve, готовность сервиса без контракта не зависает (R2.5.5).
func TestServer_NoAddrIsListening(t *testing.T) {
	t.Parallel()
	cfg := testCfg
	cfg.Addr = ""
	s := NewServer(cfg, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()
	select {
	case <-s.Listening():
	case <-time.After(5 * time.Second):
		t.Fatal("Listening не закрылся")
	}
	assert.Empty(t, s.Addr())
	cancel()
	require.NoError(t, <-done)
}
