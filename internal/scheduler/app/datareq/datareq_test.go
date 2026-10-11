package datareq_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"alveola/internal/platform/clock"
	"alveola/internal/platform/jobs"
	jobsmocks "alveola/internal/platform/jobs/mocks"
	"alveola/internal/scheduler/app/datareq"
	"alveola/internal/scheduler/app/datareq/mocks"
	"alveola/internal/scheduler/app/lease"
	leasemocks "alveola/internal/scheduler/app/lease/mocks"
	"alveola/internal/scheduler/domain"
	tenantport "alveola/internal/tenant/port"
	tenantmocks "alveola/internal/tenant/port/mocks"
)

var t0 = time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)

// fence — ограждающий номер прогона без соперников: последний номер
// области равен своему.
func fence(t *testing.T) lease.Fence {
	t.Helper()
	runs := leasemocks.NewRunRepository(t)
	runs.EXPECT().Begin(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(1, nil).Maybe()
	runs.EXPECT().Latest(mock.Anything, mock.Anything).Return(1, nil).Maybe()
	runs.EXPECT().Finish(mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil).Maybe()
	var out lease.Fence
	require.NoError(t, lease.New(runs, "pod", clock.NewFake(t0), nil).WithFence(t.Context(), lease.Job{Name: "t"},
		func(_ context.Context, f lease.Fence) (domain.Stats, error) {
			out = f
			return domain.Stats{}, nil
		}))
	return out
}

// planner — постановка в очередь-мок без транзакции.
func planner(q *jobsmocks.Enqueuer) *datareq.Planner {
	return datareq.NewPlanner(func(_ context.Context, fn func(pgx.Tx) error) error { return fn(nil) }, q)
}

// Готовая, исполненная и прерванная заявки исполнителем не трогаются:
// повтор задания после успеха ничего не меняет.
func TestExport_TerminalIsNoop(t *testing.T) {
	t.Parallel()
	tenants := tenantmocks.NewTenant(t)
	req := datareq.ExportArgs{RequestID: uuid.New(), TenantID: uuid.New()}
	for _, s := range []tenantport.DataRequestStatus{tenantport.DataRequestReady, tenantport.DataRequestCompleted, tenantport.DataRequestFailed} {
		tenants.EXPECT().GetDataRequest(mock.Anything, tenantport.GetDataRequestRequest{RequestID: req.RequestID, TenantID: req.TenantID}).
			Return(tenantport.GetDataRequestResponse{Request: tenantport.DataRequestInfo{RequestID: req.RequestID,
				TenantID: req.TenantID, Kind: tenantport.DataRequestExport, Status: s}}, nil).Once()
	}
	e := datareq.NewExecutor(datareq.ExecutorDeps{Tenants: tenants, Clock: clock.NewFake(t0), Logger: slog.New(slog.DiscardHandler)})
	for range 3 {
		_, err := e.Export(t.Context(), req, fence(t), false)
		require.NoError(t, err)
	}
}

// Хранилище архивов не настроено — заявка сразу FAILED с причиной, а
// задание успешно: повторы ничего не изменят.
func TestExport_NoArchivesFails(t *testing.T) {
	t.Parallel()
	tenants := tenantmocks.NewTenant(t)
	req := datareq.ExportArgs{RequestID: uuid.New(), TenantID: uuid.New()}
	info := tenantport.DataRequestInfo{RequestID: req.RequestID, TenantID: req.TenantID, Kind: tenantport.DataRequestExport,
		Status: tenantport.DataRequestPending}
	tenants.EXPECT().GetDataRequest(mock.Anything, mock.Anything).Return(tenantport.GetDataRequestResponse{Request: info}, nil).Once()
	tenants.EXPECT().UpdateDataRequestStatus(mock.Anything, tenantport.UpdateDataRequestStatusRequest{TenantID: req.TenantID,
		RequestID: req.RequestID, Status: tenantport.DataRequestInProgress}).Return(tenantport.UpdateDataRequestStatusResponse{}, nil).Once()
	tenants.EXPECT().UpdateDataRequestStatus(mock.Anything, mock.MatchedBy(func(u tenantport.UpdateDataRequestStatusRequest) bool {
		return u.Status == tenantport.DataRequestFailed && u.FailureReason != ""
	})).Return(tenantport.UpdateDataRequestStatusResponse{}, nil).Once()

	e := datareq.NewExecutor(datareq.ExecutorDeps{Tenants: tenants, Clock: clock.NewFake(t0), Logger: slog.New(slog.DiscardHandler)})
	_, err := e.Export(t.Context(), req, fence(t), false)
	require.NoError(t, err)
}

// Подхват: заявка в PENDING дольше 10 минут ставится в очередь повторно
// (уникально по заявке), свежая — нет: её задание ставит событие.
func TestScan_PlansStalePending(t *testing.T) {
	t.Parallel()
	tenants := tenantmocks.NewTenant(t)
	stale := tenantport.DataRequestInfo{RequestID: uuid.New(), TenantID: uuid.New(), Kind: tenantport.DataRequestExport,
		Status: tenantport.DataRequestPending, RequestedAt: t0.Add(-time.Hour)}
	fresh := tenantport.DataRequestInfo{RequestID: uuid.New(), TenantID: uuid.New(), Kind: tenantport.DataRequestExport,
		Status: tenantport.DataRequestPending, RequestedAt: t0.Add(-time.Minute)}
	tenants.EXPECT().ListDataRequests(mock.Anything, mock.MatchedBy(func(r tenantport.ListDataRequestsRequest) bool {
		return r.TenantID == uuid.Nil && len(r.Statuses) == 1 && r.Statuses[0] == tenantport.DataRequestPending
	})).Return(tenantport.ListDataRequestsResponse{Requests: []tenantport.DataRequestInfo{stale, fresh}}, nil).Once()
	q := jobsmocks.NewEnqueuer(t)
	q.EXPECT().Enqueue(mock.Anything, mock.Anything, jobs.JobArgs(datareq.ExportArgs{RequestID: stale.RequestID, TenantID: stale.TenantID}),
		mock.MatchedBy(func(o *jobs.InsertOpts) bool {
			return o.UniqueOpts.ByArgs && o.MaxAttempts == datareq.ExportMaxAttempts
		})).
		Return(nil).Once()
	e := datareq.NewExecutor(datareq.ExecutorDeps{Tenants: tenants, Planner: planner(q), Clock: clock.NewFake(t0)})
	stats, err := e.Scan(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(1), stats.Items)
}

// Истечение архивов: готовая заявка после срока — архив удалён, заявка
// COMPLETED; до срока — не трогается.
func TestExpire_RemovesArchiveAndCompletes(t *testing.T) {
	t.Parallel()
	tenants := tenantmocks.NewTenant(t)
	archives := mocks.NewArchives(t)
	expired := tenantport.DataRequestInfo{RequestID: uuid.New(), TenantID: uuid.New(), Kind: tenantport.DataRequestExport,
		Status: tenantport.DataRequestReady, ExportExpiresAt: t0.Add(-time.Minute), ExportURI: "s3://exports/a.zip"}
	alive := tenantport.DataRequestInfo{RequestID: uuid.New(), TenantID: uuid.New(), Kind: tenantport.DataRequestExport,
		Status: tenantport.DataRequestReady, ExportExpiresAt: t0.Add(time.Hour)}
	tenants.EXPECT().ListDataRequests(mock.Anything, mock.Anything).
		Return(tenantport.ListDataRequestsResponse{Requests: []tenantport.DataRequestInfo{expired, alive}}, nil).Once()
	tenants.EXPECT().GetDataRequest(mock.Anything, tenantport.GetDataRequestRequest{RequestID: expired.RequestID, TenantID: expired.TenantID}).
		Return(tenantport.GetDataRequestResponse{Request: expired}, nil).Once()
	archives.EXPECT().Key("s3://exports/a.zip").Return("a.zip", true).Once()
	archives.EXPECT().Remove(mock.Anything, "a.zip").Return(nil).Once()
	tenants.EXPECT().UpdateDataRequestStatus(mock.Anything, tenantport.UpdateDataRequestStatusRequest{TenantID: expired.TenantID,
		RequestID: expired.RequestID, Status: tenantport.DataRequestCompleted}).Return(tenantport.UpdateDataRequestStatusResponse{}, nil).Once()

	e := datareq.NewExecutor(datareq.ExecutorDeps{Tenants: tenants, Archives: archives, Clock: clock.NewFake(t0)})
	stats, err := e.Expire(t.Context(), fence(t))
	require.NoError(t, err)
	assert.Equal(t, int64(1), stats.Items)
}

// Наблюдатель сроков (10k/08): остаток 7 суток и меньше — warning, 2 —
// critical, срок прошёл — breached; показатель — число заявок по степени.
func TestMonitor_Risks(t *testing.T) {
	t.Parallel()
	tenants := tenantmocks.NewTenant(t)
	due := func(d time.Duration) tenantport.DataRequestInfo {
		return tenantport.DataRequestInfo{RequestID: uuid.New(), TenantID: uuid.New(), Kind: tenantport.DataRequestExport,
			Status: tenantport.DataRequestInProgress, DueAt: t0.Add(d)}
	}
	open := []tenantport.DataRequestInfo{due(20 * 24 * time.Hour), due(6 * 24 * time.Hour), due(24 * time.Hour), due(-time.Hour)}
	tenants.EXPECT().ListDataRequests(mock.Anything, mock.MatchedBy(func(r tenantport.ListDataRequestsRequest) bool {
		return r.TenantID == uuid.Nil && len(r.Statuses) == 2
	})).Return(tenantport.ListDataRequestsResponse{Requests: open}, nil)
	reader := sdkmetric.NewManualReader()
	m, err := datareq.NewMonitor(tenants, clock.NewFake(t0), sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	risks, err := m.Check(t.Context())
	require.NoError(t, err)
	got := map[datareq.Risk]int{}
	for _, r := range risks {
		got[r.Risk]++
	}
	assert.Equal(t, map[datareq.Risk]int{datareq.RiskWarning: 1, datareq.RiskCritical: 1, datareq.RiskBreached: 1}, got)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	values := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, metric := range sm.Metrics {
			if metric.Name != datareq.RisksMetric {
				continue
			}
			g, ok := metric.Data.(metricdata.Gauge[int64])
			require.True(t, ok)
			for _, dp := range g.DataPoints {
				risk, _ := dp.Attributes.Value("risk")
				values[risk.AsString()] = dp.Value
			}
		}
	}
	assert.Equal(t, map[string]int64{"warning": 1, "critical": 1, "breached": 1}, values)
}
