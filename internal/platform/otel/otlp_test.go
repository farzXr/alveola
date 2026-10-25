package otel

import (
	"context"
	"encoding/hex"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"
)

// otlpSink — приёмник OTLP/gRPC в процессе теста вместо Collector: копит
// присланные спаны и записи журнала.
type otlpSink struct {
	coltrace.UnimplementedTraceServiceServer

	mu    sync.Mutex
	spans []*tracepb.Span
	logs  []*logspb.LogRecord
}

func (s *otlpSink) Export(_ context.Context, req *coltrace.ExportTraceServiceRequest) (*coltrace.ExportTraceServiceResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rs := range req.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			s.spans = append(s.spans, ss.GetSpans()...)
		}
	}
	return &coltrace.ExportTraceServiceResponse{}, nil
}

// logsServer — служба журнала того же приёмника (у служб трасс и журнала
// одноимённые методы Export, поэтому отдельный тип).
type logsServer struct {
	collogs.UnimplementedLogsServiceServer
	sink *otlpSink
}

func (l logsServer) Export(_ context.Context, req *collogs.ExportLogsServiceRequest) (*collogs.ExportLogsServiceResponse, error) {
	l.sink.mu.Lock()
	defer l.sink.mu.Unlock()
	for _, rl := range req.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			l.sink.logs = append(l.sink.logs, sl.GetLogRecords()...)
		}
	}
	return &collogs.ExportLogsServiceResponse{}, nil
}

func startSink(t *testing.T) (*otlpSink, string) {
	t.Helper()
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	sink := &otlpSink{}
	srv := grpc.NewServer()
	coltrace.RegisterTraceServiceServer(srv, sink)
	collogs.RegisterLogsServiceServer(srv, logsServer{sink: sink})
	served := make(chan error, 1)
	go func() { served <- srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		assert.NoError(t, <-served, "приёмник OTLP")
	})
	return sink, "http://" + lis.Addr().String()
}

// Результат задачи R2.6.1: при заданном otel.endpoint спан и запись
// журнала уходят в Collector по OTLP, и запись несёт trace_id и span_id
// спана в полях записи OTLP (не только в тексте stdout) — по ним Loki
// хранит trace_id структурными метаданными, а Grafana строит переход
// «трасса → журнал» (tracesToLogsV2) и обратно (derivedFields).
func TestOTLP_LogRecordCarriesTraceContext(t *testing.T) {
	t.Parallel()
	sink, endpoint := startSink(t)
	cfg := testConfig()
	cfg.OTel.Endpoint = endpoint
	tel, cleanup, err := New(t.Context(), cfg, WithLogOutput(io.Discard))
	require.NoError(t, err)

	ctx, span := tel.Tracer("test").Start(t.Context(), "op")
	tel.Logger.InfoContext(ctx, "событие в спане")
	span.End()
	// cleanup сбрасывает буферы пакетных процессоров — после него всё
	// отправлено.
	cleanup()

	require.Eventually(t, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.spans) == 1 && len(sink.logs) == 1
	}, 5*time.Second, 20*time.Millisecond)

	sink.mu.Lock()
	defer sink.mu.Unlock()
	traceID := span.SpanContext().TraceID()
	spanID := span.SpanContext().SpanID()
	assert.Equal(t, hex.EncodeToString(traceID[:]), hex.EncodeToString(sink.spans[0].GetTraceId()))
	rec := sink.logs[0]
	assert.Equal(t, "событие в спане", rec.GetBody().GetStringValue())
	assert.Equal(t, traceID[:], rec.GetTraceId(), "trace_id в поле записи OTLP")
	assert.Equal(t, spanID[:], rec.GetSpanId(), "span_id в поле записи OTLP")
}
