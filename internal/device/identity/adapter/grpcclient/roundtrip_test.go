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
	v1 "alveola/gen/alveola/deviceidentity/v1"
	"alveola/internal/device/identity/adapter/grpcclient"
	"alveola/internal/device/identity/adapter/grpcin"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

type fake struct {
	port.DeviceRegistry

	resolved port.ResolveDeviceResponse
	devices  port.ListDevicesResponse
	batch    port.ResolveDevicesRequest
	listed   port.ListDevicesRequest
	got      port.GetDeviceRequest
	err      error
}

func (f *fake) GetDevice(_ context.Context, r port.GetDeviceRequest) (port.GetDeviceResponse, error) {
	f.got = r
	if len(f.devices.Devices) == 0 {
		return port.GetDeviceResponse{}, f.err
	}
	return port.GetDeviceResponse{Device: f.devices.Devices[0]}, f.err
}

func (f *fake) ResolveDevice(context.Context, port.ResolveDeviceRequest) (port.ResolveDeviceResponse, error) {
	return f.resolved, f.err
}

func (f *fake) ResolveDevices(_ context.Context, r port.ResolveDevicesRequest) (port.ResolveDevicesResponse, error) {
	f.batch = r
	out := port.ResolveDevicesResponse{}
	for range r.Devices {
		out.Results = append(out.Results, f.resolved)
	}
	return out, f.err
}

func (f *fake) ListDevices(_ context.Context, r port.ListDevicesRequest) (port.ListDevicesResponse, error) {
	f.listed = r
	return f.devices, f.err
}

// Сервер процесса — как в монолите: методы разрешения без x-tenant-id.
func dial(t *testing.T, f *fake) *grpcclient.Client {
	t.Helper()
	cfg := config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}
	s := grpcx.NewServer(cfg, slog.New(slog.DiscardHandler), grpcx.WithoutTenant(grpcin.SystemMethods...))
	grpcin.New(f, nil).Register(s.Registrar())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	c, closeConn, err := grpcclient.Dial(s.Addr(), cfg)
	require.NoError(t, err)
	t.Cleanup(closeConn)
	return c
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	tenant, site := uuid.New(), uuid.New()
	at := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	f := &fake{
		resolved: port.ResolveDeviceResponse{Valid: true, TenantID: tenant, SiteID: site, Room: "312", RetentionDays: 90,
			BindingGeneration: 7, CacheTTLSeconds: 300},
		devices: port.ListDevicesResponse{Page: port.PageResponse{NextCursor: "c2"}, Devices: []port.Device{{
			DeviceID: uuid.New(), TenantID: tenant, SerialNumber: "SN-1", Room: "4", Status: port.DeviceStatusBound,
			SiteID: site, BindingGeneration: 3, RequestedTelemetryIntervalSec: 60, ReportedTelemetryIntervalSec: 30,
			ProvisionedAt: at, BoundAt: at, UnboundAt: at}}},
	}
	c := dial(t, f)

	one, err := c.ResolveDevice(t.Context(), port.ResolveDeviceRequest{DeviceID: uuid.New(), CertificateSerialHex: "0a"})
	require.NoError(t, err)
	assert.Equal(t, f.resolved, one)

	req := port.ResolveDevicesRequest{Devices: []port.ResolveDeviceRequest{{DeviceID: uuid.New()}, {DeviceID: uuid.New(),
		CertificateSerialHex: "0b"}}}
	many, err := c.ResolveDevices(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, req, f.batch)
	assert.Equal(t, []port.ResolveDeviceResponse{f.resolved, f.resolved}, many.Results)

	list := port.ListDevicesRequest{TenantID: tenant, SiteFilter: port.SiteFilter{SiteIDs: []uuid.UUID{site},
		IncludeUnassigned: true}, Page: port.PageRequest{Cursor: "c1", Limit: 200}}
	devices, err := c.ListDevices(t.Context(), list)
	require.NoError(t, err)
	assert.Equal(t, list, f.listed)
	assert.Equal(t, f.devices, devices)

	get := port.GetDeviceRequest{DeviceID: f.devices.Devices[0].DeviceID, TenantID: tenant}
	card, err := c.GetDevice(t.Context(), get)
	require.NoError(t, err)
	assert.Equal(t, get, f.got)
	assert.Equal(t, f.devices.Devices[0], card.Device)
}

// Отказ разрешения — не ошибка: причина доходит значением перечисления.
func TestRoundTrip_Failure(t *testing.T) {
	t.Parallel()
	tenant := uuid.New()
	for _, failure := range []port.FailureClass{port.FailureDeviceUnknown, port.FailureDeviceUnbound,
		port.FailureDeviceBlocked, port.FailureTenantSuspended, port.FailureTenantBlocked} {
		c := dial(t, &fake{resolved: port.ResolveDeviceResponse{TenantID: tenant, Failure: failure}})
		got, err := c.ResolveDevice(t.Context(), port.ResolveDeviceRequest{DeviceID: uuid.New()})
		require.NoError(t, err)
		assert.Equal(t, port.ResolveDeviceResponse{TenantID: tenant, Failure: failure}, got)
	}
}

func TestRoundTrip_ErrorKind(t *testing.T) {
	t.Parallel()
	c := dial(t, &fake{err: apperr.New(apperr.Unavailable, "реестр недоступен")})
	_, err := c.ResolveDevices(t.Context(), port.ResolveDevicesRequest{Devices: []port.ResolveDeviceRequest{{DeviceID: uuid.New()}}})
	assert.Equal(t, apperr.Unavailable, apperr.KindOf(err))
}

// Перечень устройств — только с организацией в заголовке, как все методы
// организации; разрешение — без неё.
func TestListDevices_NeedsTenantHeader(t *testing.T) {
	t.Parallel()
	cfg := config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}
	s := grpcx.NewServer(cfg, slog.New(slog.DiscardHandler), grpcx.WithoutTenant(grpcin.SystemMethods...))
	grpcin.New(&fake{}, nil).Register(s.Registrar())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	conn, err := grpcx.Dial(s.Addr(), cfg, v1.DeviceRegistryService_ServiceDesc.ServiceName)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // конец теста
	_, err = v1.NewDeviceRegistryServiceClient(conn).ListDevices(t.Context(), &v1.ListDevicesRequest{TenantId: uuid.NewString()})
	assert.Equal(t, apperr.BadRequest, apperr.KindOf(err))
	_, err = v1.NewDeviceRegistryServiceClient(conn).ResolveDevice(t.Context(), &v1.ResolveDeviceRequest{DeviceId: uuid.NewString()})
	assert.NoError(t, err)
}

// Каждое значение перечислений контракта, которое модуль порождает, имеет
// значение порта.
func TestEnums_CoverContract(t *testing.T) {
	t.Parallel()
	for num, name := range v1.DeviceStatus_name {
		if num != 0 {
			assert.Equal(t, v1.DeviceStatus(num), grpcin.Statuses.Wire(grpcin.Statuses.Port(v1.DeviceStatus(num))), name)
		}
	}
	for _, f := range []commonv1.FailureClass{commonv1.FailureClass_FAILURE_CLASS_DEVICE_UNKNOWN,
		commonv1.FailureClass_FAILURE_CLASS_DEVICE_UNBOUND, commonv1.FailureClass_FAILURE_CLASS_DEVICE_BLOCKED,
		commonv1.FailureClass_FAILURE_CLASS_TENANT_SUSPENDED, commonv1.FailureClass_FAILURE_CLASS_TENANT_BLOCKED} {
		assert.Equal(t, f, grpcin.Failures.Wire(grpcin.Failures.Port(f)), f.String())
	}
}
