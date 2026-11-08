package grpcclient_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "alveola/gen/alveola/deviceruntime/v1"
	"alveola/internal/device/runtime/adapter/grpcclient"
	"alveola/internal/device/runtime/adapter/grpcin"
	"alveola/internal/device/runtime/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

// fake — порт, запоминающий запрос и отдающий заданный ответ.
type fake struct {
	asked  any
	status port.DeviceConnectivity
	cmd    port.Command
	page   port.ListCommandsResponse
	err    error
}

func (f *fake) GetDeviceStatus(_ context.Context, r port.GetDeviceStatusRequest) (port.GetDeviceStatusResponse, error) {
	f.asked = r
	return port.GetDeviceStatusResponse{Connectivity: f.status}, f.err
}

func (f *fake) BatchGetDeviceStatus(_ context.Context, r port.BatchGetDeviceStatusRequest) (port.BatchGetDeviceStatusResponse, error) {
	f.asked = r
	return port.BatchGetDeviceStatusResponse{Items: []port.DeviceConnectivity{f.status, f.status}}, f.err
}

func (f *fake) EnqueueCommand(_ context.Context, r port.EnqueueCommandRequest) (port.EnqueueCommandResponse, error) {
	f.asked = r
	return port.EnqueueCommandResponse{Command: f.cmd}, f.err
}

func (f *fake) GetCommand(_ context.Context, r port.GetCommandRequest) (port.GetCommandResponse, error) {
	f.asked = r
	return port.GetCommandResponse{Command: f.cmd}, f.err
}

func (f *fake) ListCommands(_ context.Context, r port.ListCommandsRequest) (port.ListCommandsResponse, error) {
	f.asked = r
	return f.page, f.err
}

func (f *fake) PurgeTenantData(_ context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	f.asked = r
	return port.PurgeTenantDataResponse{DeletedCommands: 7}, f.err
}

func dial(t *testing.T, f *fake) *grpcclient.Client {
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
	return c
}

// Все методы порта проходят через контракт без потерь: запрос доходит до
// порта сервера, ответ — до вызывающего.
func TestRoundTrip(t *testing.T) {
	t.Parallel()
	tenant, device := uuid.New(), uuid.New()
	at := time.Date(2026, 11, 8, 10, 0, 0, 0, time.UTC)
	f := &fake{
		status: port.DeviceConnectivity{DeviceID: device, TenantID: tenant, SiteID: uuid.New(), State: port.StateOffline,
			Reason: port.ReasonNotReturnedAfterMaintenance, LastSeenAt: at, ChangedAt: at.Add(time.Minute), TimeoutSec: 85},
		cmd: port.Command{ID: uuid.New(), TenantID: tenant, DeviceID: device, Kind: port.CommandSetTelemetryInterval,
			State: port.CommandPublished, TelemetryIntervalSec: 300, FailureReason: "нет ответа",
			RequestedBy: port.Actor{Type: "USER", ID: uuid.NewString()}, CreatedAt: at, PublishedAt: at.Add(time.Second),
			ExpiresAt: at.Add(time.Hour)},
	}
	f.page = port.ListCommandsResponse{Commands: []port.Command{f.cmd}, Page: port.PageResponse{NextCursor: "c2"}}
	c := dial(t, f)
	ctx := t.Context()

	st, err := c.GetDeviceStatus(ctx, port.GetDeviceStatusRequest{TenantID: tenant, DeviceID: device})
	require.NoError(t, err)
	assert.Equal(t, port.GetDeviceStatusRequest{TenantID: tenant, DeviceID: device}, f.asked)
	assert.Equal(t, f.status, st.Connectivity)

	batch := port.BatchGetDeviceStatusRequest{TenantID: tenant, DeviceIDs: []uuid.UUID{device, uuid.New()}}
	bs, err := c.BatchGetDeviceStatus(ctx, batch)
	require.NoError(t, err)
	assert.Equal(t, batch, f.asked)
	assert.Equal(t, []port.DeviceConnectivity{f.status, f.status}, bs.Items)

	enq := port.EnqueueCommandRequest{TenantID: tenant, DeviceID: device, Kind: port.CommandReboot,
		RequestedBy: port.Actor{Type: "PLATFORM_OPERATOR", ID: "op-1"}, IdempotencyKey: "k1"}
	ec, err := c.EnqueueCommand(ctx, enq)
	require.NoError(t, err)
	assert.Equal(t, enq, f.asked)
	assert.Equal(t, f.cmd, ec.Command)

	gc, err := c.GetCommand(ctx, port.GetCommandRequest{TenantID: tenant, CommandID: f.cmd.ID})
	require.NoError(t, err)
	assert.Equal(t, f.cmd, gc.Command)

	list := port.ListCommandsRequest{TenantID: tenant, DeviceID: device, Page: port.PageRequest{Cursor: "c1", Limit: 50}}
	lc, err := c.ListCommands(ctx, list)
	require.NoError(t, err)
	assert.Equal(t, list, f.asked)
	assert.Equal(t, f.page, lc)

	purge := port.PurgeTenantDataRequest{TenantID: tenant, DataRequestID: uuid.New()}
	pr, err := c.PurgeTenantData(ctx, purge)
	require.NoError(t, err)
	assert.Equal(t, purge, f.asked)
	assert.Equal(t, int64(7), pr.DeletedCommands)

	_, err = c.EnqueueCommand(ctx, port.EnqueueCommandRequest{TenantID: tenant, DeviceID: device,
		Kind: port.CommandRequestDiagnostics, RequestedBy: port.Actor{Type: "SYSTEM", ID: "ota-rollout"}})
	require.NoError(t, err)
	enq, ok := f.asked.(port.EnqueueCommandRequest)
	require.True(t, ok)
	assert.Equal(t, port.Actor{Type: "SYSTEM", ID: "ota-rollout"}, enq.RequestedBy)
}

// Ошибка порта доходит до вызывающего тем же видом.
func TestRoundTrip_Errors(t *testing.T) {
	t.Parallel()
	c := dial(t, &fake{err: apperr.New(apperr.NotFound, "команда не найдена")})
	_, err := c.GetCommand(t.Context(), port.GetCommandRequest{TenantID: uuid.New(), CommandID: uuid.New()})
	require.Error(t, err)
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
}

// Каждое значение перечислений контракта, кроме UNSPECIFIED, имеет пару в
// порту. STATUS_REASON_TENANT_SUSPENDED модуль не порождает.
func TestEnums_CoverContract(t *testing.T) {
	t.Parallel()
	for num, name := range v1.ConnectivityState_name {
		if num != 0 {
			assert.Equal(t, v1.ConnectivityState(num), grpcin.States.Wire(grpcin.States.Port(v1.ConnectivityState(num))), name)
		}
	}
	for num, name := range v1.StatusReason_name {
		if num != 0 && v1.StatusReason(num) != v1.StatusReason_STATUS_REASON_TENANT_SUSPENDED {
			assert.Equal(t, v1.StatusReason(num), grpcin.Reasons.Wire(grpcin.Reasons.Port(v1.StatusReason(num))), name)
		}
	}
	for num, name := range v1.CommandKind_name {
		if num != 0 {
			assert.Equal(t, v1.CommandKind(num), grpcin.Kinds.Wire(grpcin.Kinds.Port(v1.CommandKind(num))), name)
		}
	}
	for num, name := range v1.CommandState_name {
		if num != 0 {
			assert.Equal(t, v1.CommandState(num), grpcin.CommandStates.Wire(grpcin.CommandStates.Port(v1.CommandState(num))), name)
		}
	}
}
