package grpcclient_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	v1 "alveola/gen/alveola/aggregation/v1"
	commonv1 "alveola/gen/alveola/common/v1"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
	"alveola/internal/telemetry/aggregation/adapter/grpcclient"
	"alveola/internal/telemetry/aggregation/adapter/grpcin"
	"alveola/internal/telemetry/aggregation/port"
)

// fake — порт с заготовленными ответами; запоминает запросы.
type fake struct {
	latest    port.GetLatestReadingsResponse
	history   port.GetHistoryResponse
	csv       []byte
	exportErr error
	asked     []any
}

func (f *fake) GetLatestReadings(_ context.Context, r port.GetLatestReadingsRequest) (port.GetLatestReadingsResponse, error) {
	f.asked = append(f.asked, r)
	return f.latest, nil
}

func (f *fake) GetHistory(_ context.Context, r port.GetHistoryRequest) (port.GetHistoryResponse, error) {
	f.asked = append(f.asked, r)
	return f.history, nil
}

func (f *fake) UpdateRetention(_ context.Context, r port.UpdateRetentionRequest) (port.UpdateRetentionResponse, error) {
	f.asked = append(f.asked, r)
	return port.UpdateRetentionResponse{AffectedRows: 42, MaterializationStarted: true}, nil
}

func (f *fake) PurgeTenantData(_ context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	f.asked = append(f.asked, r)
	return port.PurgeTenantDataResponse{DeletedReadings: 3, DeletedHourly: 2, DeletedDaily: 1}, nil
}

// ExportHistory пишет CSV мелкими кусками: сервер обязан собрать их в
// части не больше ExportChunk.
func (f *fake) ExportHistory(_ context.Context, r port.ExportHistoryRequest, w io.Writer) (port.ExportHistoryResponse, error) {
	f.asked = append(f.asked, r)
	for b := f.csv; len(b) > 0; {
		k := min(1000, len(b))
		if _, err := w.Write(b[:k]); err != nil {
			return port.ExportHistoryResponse{}, err
		}
		b = b[k:]
	}
	if f.exportErr != nil {
		return port.ExportHistoryResponse{}, f.exportErr
	}
	return port.ExportHistoryResponse{RowsWritten: int64(bytes.Count(f.csv, []byte("\n")))}, nil
}

func serve(t *testing.T, f *fake) (*grpcclient.Client, string) {
	t.Helper()
	cfg := config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}
	s := grpcx.NewServer(cfg, slog.New(slog.DiscardHandler))
	grpcin.New(f).Register(s.Registrar())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	c, closeConn, err := grpcclient.Dial(s.Addr(), cfg)
	require.NoError(t, err)
	t.Cleanup(closeConn)
	return c, s.Addr()
}

func TestRoundTrip_Unary(t *testing.T) {
	t.Parallel()
	tenant, device := uuid.New(), uuid.New()
	at := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	point := port.RawPoint{ObservedAt: at, CO2PPM: 812.5, TemperatureC: 21.25, HumidityPct: 40.5, AQI: 57,
		AQIDominantMetric: port.MetricCO2PPM, AQIFormulaVersion: 2}
	f := &fake{
		latest: port.GetLatestReadingsResponse{Items: []port.LatestReading{
			{DeviceID: device, SiteID: uuid.New(), Room: "302", Point: point, Stale: true, ActiveAlertCount: 2},
			{DeviceID: uuid.New(), Point: point}}},
		history: port.GetHistoryResponse{DeviceID: device, Resolution: port.ResolutionHour,
			AQIFormulaVersions: []int32{1, 2}, AvailableFrom: at, Aggregated: []port.AggregatePoint{{BucketStart: at,
				CO2PPM: port.AggregateValue{Avg: 800, Max: 900}, TemperatureC: port.AggregateValue{Avg: 21, Max: 22},
				HumidityPct: port.AggregateValue{Avg: 40, Max: 41}, AQI: port.AggregateValue{Avg: 50, Max: 60},
				Samples: 120, AQIFormulaVersion: 2}}},
	}
	c, _ := serve(t, f)

	lreq := port.GetLatestReadingsRequest{TenantID: tenant, DeviceIDs: []uuid.UUID{device},
		SiteFilter: port.SiteFilter{SiteIDs: []uuid.UUID{uuid.New()}, IncludeUnassigned: true}}
	latest, err := c.GetLatestReadings(t.Context(), lreq)
	require.NoError(t, err)
	assert.Equal(t, f.latest, latest)

	hreq := port.GetHistoryRequest{TenantID: tenant, DeviceID: device, Resolution: port.ResolutionHour,
		Range: port.TimeRange{From: at, To: at.Add(24 * time.Hour)}, MaxPoints: 500}
	hist, err := c.GetHistory(t.Context(), hreq)
	require.NoError(t, err)
	assert.Equal(t, f.history, hist)

	rreq := port.UpdateRetentionRequest{TenantID: tenant, RetentionDays: 365}
	ret, err := c.UpdateRetention(t.Context(), rreq)
	require.NoError(t, err)
	assert.Equal(t, port.UpdateRetentionResponse{AffectedRows: 42, MaterializationStarted: true}, ret)

	preq := port.PurgeTenantDataRequest{TenantID: tenant, DataRequestID: uuid.New()}
	purged, err := c.PurgeTenantData(t.Context(), preq)
	require.NoError(t, err)
	assert.Equal(t, port.PurgeTenantDataResponse{DeletedReadings: 3, DeletedHourly: 2, DeletedDaily: 1}, purged)

	assert.Equal(t, []any{lreq, hreq, rreq, preq}, f.asked)
}

func TestRoundTrip_RawHistoryKeepsEmptySeries(t *testing.T) {
	t.Parallel()
	device := uuid.New()
	f := &fake{history: port.GetHistoryResponse{DeviceID: device, Resolution: port.ResolutionRaw,
		AQIFormulaVersions: []int32{}, Comparable: true, Raw: []port.RawPoint{}}}
	c, _ := serve(t, f)
	got, err := c.GetHistory(t.Context(), port.GetHistoryRequest{TenantID: uuid.New(), DeviceID: device,
		Resolution: port.ResolutionRaw})
	require.NoError(t, err)
	assert.Equal(t, f.history, got)
	assert.NotNil(t, got.Raw)
	assert.Nil(t, got.Aggregated)
}

func TestExportHistory_StreamsChunks(t *testing.T) {
	t.Parallel()
	var csv strings.Builder
	csv.WriteString("device_id,observed_at\n")
	for range 9000 {
		csv.WriteString(uuid.NewString() + ",2026-11-07T10:00:00Z\n")
	}
	f := &fake{csv: []byte(csv.String())}
	require.Greater(t, len(f.csv), 4*grpcin.ExportChunk)
	c, _ := serve(t, f)

	req := port.ExportHistoryRequest{TenantID: uuid.New(), DeviceIDs: []uuid.UUID{uuid.New()},
		Resolution: port.ResolutionRaw, DataRequestID: uuid.New(),
		Range: port.TimeRange{From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}
	var got bytes.Buffer
	resp, err := c.ExportHistory(t.Context(), req, &got)
	require.NoError(t, err)
	assert.Equal(t, int64(9001), resp.RowsWritten)
	assert.Equal(t, f.csv, got.Bytes())
	assert.Equal(t, []any{req}, f.asked)
}

func TestExportHistory_ErrorAfterDataKeepsKind(t *testing.T) {
	t.Parallel()
	f := &fake{csv: bytes.Repeat([]byte("x\n"), grpcin.ExportChunk), exportErr: apperr.New(apperr.NotFound, "нет")}
	c, _ := serve(t, f)
	var got bytes.Buffer
	_, err := c.ExportHistory(t.Context(), port.ExportHistoryRequest{TenantID: uuid.New()}, &got)
	require.Error(t, err)
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
	assert.NotZero(t, got.Len(), "часть CSV пришла до ошибки: вызывающий отбрасывает её по ошибке")
}

// TestExportHistory_TenantHeader: поток проходит ту же проверку
// организации, что и унарные вызовы.
func TestExportHistory_TenantHeader(t *testing.T) {
	t.Parallel()
	f := &fake{csv: []byte("a\n")}
	_, addr := serve(t, f)
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // конец теста
	rpc := v1.NewTelemetryAggregationServiceClient(conn)
	tenant := uuid.New()
	req := &v1.ExportHistoryRequest{TenantId: tenant.String()}

	recv := func(ctx context.Context) error {
		s, err := rpc.ExportHistory(ctx, req)
		if err != nil {
			return err
		}
		for {
			if _, err := s.Recv(); err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return err
			}
		}
	}
	assert.Equal(t, codes.InvalidArgument, status.Code(recv(t.Context())), "без заголовка")
	assert.Equal(t, codes.PermissionDenied, status.Code(recv(grpcx.WithTenant(t.Context(), uuid.New()))), "чужая организация")
	require.NoError(t, recv(grpcx.WithTenant(t.Context(), tenant)))
	assert.Len(t, f.asked, 1)
}

func TestEnums_CoverContract(t *testing.T) {
	t.Parallel()
	for num, name := range v1.Resolution_name {
		if num != 0 {
			assert.Equal(t, v1.Resolution(num), grpcin.Resolutions.Wire(grpcin.Resolutions.Port(v1.Resolution(num))), name)
		}
	}
	for num, name := range commonv1.Metric_name {
		if num != 0 && commonv1.Metric(num) != commonv1.Metric_METRIC_AQI {
			assert.Equal(t, commonv1.Metric(num), grpcin.Metrics.Wire(grpcin.Metrics.Port(commonv1.Metric(num))), name)
		}
	}
	assert.Empty(t, grpcin.Metrics.Port(commonv1.Metric_METRIC_AQI),
		"индекс не бывает доминирующей метрикой самого себя: Gateway опускает пустое значение")
}
