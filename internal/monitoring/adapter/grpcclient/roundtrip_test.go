package grpcclient_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	commonv1 "alveola/gen/alveola/common/v1"
	"alveola/internal/monitoring/adapter/grpcclient"
	"alveola/internal/monitoring/adapter/grpcin"
	"alveola/internal/monitoring/port"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

type fake struct {
	port.MonitoringRules // методы, которые тест не вызывает

	page  port.ListAlertsResponse
	asked port.ListAlertsRequest
}

func (f *fake) ListAlerts(_ context.Context, r port.ListAlertsRequest) (port.ListAlertsResponse, error) {
	f.asked = r
	return f.page, nil
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	cfg := config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}
	s := grpcx.NewServer(cfg, slog.New(slog.DiscardHandler))
	tenant := uuid.New()
	at := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	f := &fake{page: port.ListAlertsResponse{Page: port.PageResponse{NextCursor: "c2"}, Alerts: []port.Alert{{
		ID: uuid.New(), TenantID: tenant, DeviceID: uuid.New(), SiteID: uuid.New(), RuleID: uuid.New(),
		Kind: port.KindThresholdBreach, State: port.AlertStateResolved, DedupKey: "k", Severity: port.RuleSeverityCritical,
		Metric: port.RuleMetricCO2PPM, Value: 1200.5, Threshold: 1000, Seq: 4, RepeatIndex: 2, TriggeredAt: at,
		AcknowledgedAt: at, AcknowledgedBy: uuid.New(), ResolvedAt: at, Resolution: port.ResolutionManual,
		ResolvedBy: uuid.New(), ResolutionComment: "проветрили", OfflineReason: port.OfflineHeartbeatTimeout}}}}
	grpcin.New(f).Register(s.Registrar())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	c, closeConn, err := grpcclient.Dial(s.Addr(), cfg)
	require.NoError(t, err)
	t.Cleanup(closeConn)

	req := port.ListAlertsRequest{TenantID: tenant, DeviceID: uuid.New(),
		States: []port.AlertState{port.AlertStateFiring, port.AlertStateAcknowledged},
		Kinds:  []port.AlertKind{port.KindDeviceOffline}, Range: port.TimeRange{From: at, To: at.Add(time.Hour)},
		SiteFilter: port.SiteFilter{SiteIDs: []uuid.UUID{uuid.New()}, IncludeUnassigned: true},
		Page:       port.PageRequest{Cursor: "c1", Limit: 200}}
	got, err := c.ListAlerts(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, req, f.asked)
	assert.Equal(t, f.page, got)
}

func TestEnums_CoverContract(t *testing.T) {
	t.Parallel()
	for num, name := range commonv1.AlertState_name {
		if num != 0 {
			assert.Equal(t, commonv1.AlertState(num), grpcin.AlertStates.Wire(grpcin.AlertStates.Port(commonv1.AlertState(num))), name)
		}
	}
	for num, name := range commonv1.AlertKind_name {
		if num != 0 {
			assert.Equal(t, commonv1.AlertKind(num), grpcin.AlertKinds.Wire(grpcin.AlertKinds.Port(commonv1.AlertKind(num))), name)
		}
	}
	for num, name := range commonv1.AlertResolution_name {
		if num != 0 {
			assert.Equal(t, commonv1.AlertResolution(num), grpcin.Resolutions.Wire(grpcin.Resolutions.Port(commonv1.AlertResolution(num))), name)
		}
	}
	for num, name := range commonv1.Severity_name {
		if num != 0 {
			assert.Equal(t, commonv1.Severity(num), grpcin.Severities.Wire(grpcin.Severities.Port(commonv1.Severity(num))), name)
		}
	}
	for num, name := range commonv1.Metric_name {
		if num != 0 {
			assert.Equal(t, commonv1.Metric(num), grpcin.Metrics.Wire(grpcin.Metrics.Port(commonv1.Metric(num))), name)
		}
	}
}
