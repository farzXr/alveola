package svc

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
	"alveola/internal/platform/httpx"
)

func testApp(grpcAddr string) *App {
	logger := slog.New(slog.DiscardHandler)
	health := httpx.NewHealth()
	mux := http.NewServeMux()
	mux.Handle("GET /readyz", health.Readiness())
	ops := httpx.NewServer("ops", "127.0.0.1:0", mux,
		config.HTTP{ShutdownTimeout: time.Second, ReadHeaderTimeout: time.Second, WriteTimeout: time.Second}, logger)
	return &App{Logger: logger, Health: health, Ops: ops,
		GRPC: grpcx.NewServer(config.GRPC{Addr: grpcAddr, ShutdownTimeout: time.Second}, logger)}
}

func readyz(t *testing.T, addr string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/readyz", http.NoBody)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

// Готовность — вместе со слушателем gRPC: в ответе зонда есть условие
// запуска grpc (R2.5.5).
func TestApp_ReadyWithGRPCListener(t *testing.T) {
	t.Parallel()
	app := testApp("127.0.0.1:0")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- app.Run(ctx) }()
	<-app.Ops.Listening()
	<-app.GRPC.Listening()
	code, body := readyz(t, app.Ops.Addr())
	assert.Equal(t, http.StatusOK, code)
	assert.JSONEq(t, `{"status":"ready","checks":{"grpc":"ok"}}`, body)
	cancel()
	require.NoError(t, <-done)
}

// Порт gRPC занят: Run сразу завершается ошибкой bind — процесс выходит, а
// не остаётся с зондом 200 без слушателя (R2.5.5).
func TestApp_GRPCBindFailureStopsRun(t *testing.T) {
	t.Parallel()
	busy, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, busy.Close()) })
	app := testApp(busy.Addr().String())
	done := make(chan error, 1)
	go func() { done <- app.Run(t.Context()) }()
	select {
	case err := <-done:
		require.Error(t, err)
		assert.Contains(t, err.Error(), "слушатель gRPC")
	case <-time.After(10 * time.Second):
		t.Fatal("Run не завершился при занятом порте gRPC")
	}
}
