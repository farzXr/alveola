package grpcclient_test

import (
	"context"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"alveola/internal/device/identity/adapter/grpcclient"
	"alveola/internal/device/identity/adapter/grpcin"
	"alveola/internal/device/identity/port"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

// registry — порт реестра, запоминающий запрос (R2.5.5: все методы).
type registry struct {
	port.DeviceRegistry

	asked  any
	device port.Device
	found  port.FindDeviceBySerialResponse
	bound  []port.BoundDevice
	err    error
}

func (f *registry) BindDevice(_ context.Context, r port.BindDeviceRequest) (port.BindDeviceResponse, error) {
	f.asked = r
	return port.BindDeviceResponse{Device: f.device}, f.err
}

func (f *registry) UnbindDevice(_ context.Context, r port.UnbindDeviceRequest) (port.UnbindDeviceResponse, error) {
	f.asked = r
	return port.UnbindDeviceResponse{Device: f.device, NewClaimCode: "ABCDE-FGHJK"}, f.err
}

func (f *registry) AssignDeviceToSite(_ context.Context, r port.AssignDeviceToSiteRequest) (port.AssignDeviceToSiteResponse, error) {
	f.asked = r
	return port.AssignDeviceToSiteResponse{Device: f.device}, f.err
}

func (f *registry) DetachDeviceFromSite(_ context.Context, r port.DetachDeviceFromSiteRequest) (port.DetachDeviceFromSiteResponse, error) {
	f.asked = r
	return port.DetachDeviceFromSiteResponse{Device: f.device}, f.err
}

func (f *registry) CountDevices(_ context.Context, r port.CountDevicesRequest) (port.CountDevicesResponse, error) {
	f.asked = r
	counts := map[uuid.UUID]int32{}
	for i, id := range r.SiteIDs {
		counts[id] = int32(i + 1) // #nosec G115 -- два элемента
	}
	return port.CountDevicesResponse{BoundCount: 9, SiteCounts: counts}, f.err
}

func (f *registry) ForceRebindDevice(_ context.Context, r port.ForceRebindDeviceRequest) (port.ForceRebindDeviceResponse, error) {
	f.asked = r
	return port.ForceRebindDeviceResponse{Device: f.device, NewClaimCode: "KLMNP-QRSTU"}, f.err
}

func (f *registry) FindDeviceBySerial(_ context.Context, r port.FindDeviceBySerialRequest) (port.FindDeviceBySerialResponse, error) {
	f.asked = r
	return f.found, f.err
}

func (f *registry) ResetClaimCode(_ context.Context, r port.ResetClaimCodeRequest) (port.ResetClaimCodeResponse, error) {
	f.asked = r
	return port.ResetClaimCodeResponse{DeviceID: r.DeviceID, NewClaimCode: "VWXYZ-23456"}, f.err
}

func (f *registry) PurgeTenantData(_ context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	f.asked = r
	return port.PurgeTenantDataResponse{UnboundDevices: 3}, f.err
}

func (f *registry) ListBoundDevices(_ context.Context, r port.ListBoundDevicesRequest) (port.ListBoundDevicesResponse, error) {
	f.asked = r
	return port.ListBoundDevicesResponse{Devices: f.bound, Page: port.PageResponse{NextCursor: "n"}}, f.err
}

func (f *registry) RevokeCertificate(_ context.Context,
	r provisioningport.RevokeCertificateRequest) (provisioningport.RevokeCertificateResponse, error) {
	f.asked = r
	return provisioningport.RevokeCertificateResponse{RevokedSerialsHex: []string{"0a"},
		RevokedAt: time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC), ClientIDBanned: true}, f.err
}

func dialRegistry(t *testing.T, f *registry) *grpcclient.Client {
	t.Helper()
	cfg := config.GRPC{Addr: "127.0.0.1:0", ShutdownTimeout: time.Second, CallTimeout: 5 * time.Second}
	s := grpcx.NewServer(cfg, slog.New(slog.DiscardHandler), grpcx.WithoutTenant(grpcin.SystemMethods...))
	grpcin.New(f, f).Register(s.Registrar())
	grpcin.NewProvisioning(f, f).Register(s.Registrar())
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx) }() //nolint:errcheck // отмена контекста теста
	<-s.Listening()
	c, closeConn, err := grpcclient.Dial(s.Addr(), cfg)
	require.NoError(t, err)
	t.Cleanup(closeConn)
	return c
}

// Запросы и ответы изменяющих методов и методов консоли поддержки
// проходят контракт без потерь (R2.5.5).
func TestRegistryRoundTrip(t *testing.T) {
	t.Parallel()
	tenant, site, user, dev := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	f := &registry{device: port.Device{DeviceID: dev, TenantID: tenant, SerialNumber: "SN-5", Status: port.DeviceStatusBound,
		SiteID: site, BindingGeneration: 2, RequestedTelemetryIntervalSec: 30, ProvisionedAt: at, BoundAt: at}}
	f.found = port.FindDeviceBySerialResponse{Device: f.device, TenantName: "Гимназия", ClaimLockedUntil: at,
		Certificate: &port.CertificateStatus{CertificateSerialHex: "0c", State: "REVOKED", RevocationReason: "LOST",
			IssuedAt: at, ExpiresAt: at, RevokedAt: at},
		RecentFailures: []port.RecentFailure{{FailureClass: "DEVICE_UNBOUND", OccurredAt: at, Count: 4}}}
	f.bound = []port.BoundDevice{{DeviceID: dev, TenantID: tenant, SiteID: site}, {DeviceID: uuid.New(), TenantID: tenant}}
	c := dialRegistry(t, f)
	ctx := t.Context()

	bind := port.BindDeviceRequest{TenantID: tenant, SerialNumber: "SN-5", ClaimCode: "abcde fghjk", Room: "12",
		SiteID: site, RequestedBy: user, ClientAddress: netip.MustParseAddr("192.0.2.7")}
	got, err := c.BindDevice(ctx, bind)
	require.NoError(t, err)
	assert.Equal(t, bind, f.asked)
	assert.Equal(t, f.device, got.Device)

	unbind := port.UnbindDeviceRequest{DeviceID: dev, TenantID: tenant, RequestedBy: user}
	u, err := c.UnbindDevice(ctx, unbind)
	require.NoError(t, err)
	assert.Equal(t, unbind, f.asked)
	assert.Equal(t, "ABCDE-FGHJK", u.NewClaimCode)

	assign := port.AssignDeviceToSiteRequest{TenantID: tenant, DeviceID: dev, SiteID: site, ChangedByUserID: user}
	_, err = c.AssignDeviceToSite(ctx, assign)
	require.NoError(t, err)
	assert.Equal(t, assign, f.asked)
	detach := port.DetachDeviceFromSiteRequest{TenantID: tenant, DeviceID: dev, ChangedByUserID: user}
	_, err = c.DetachDeviceFromSite(ctx, detach)
	require.NoError(t, err)
	assert.Equal(t, detach, f.asked)

	other := uuid.New()
	n, err := c.CountDevices(ctx, port.CountDevicesRequest{TenantID: tenant, SiteIDs: []uuid.UUID{site, other}})
	require.NoError(t, err)
	assert.Equal(t, port.CountDevicesResponse{BoundCount: 9, SiteCounts: map[uuid.UUID]int32{site: 1, other: 2}}, n)

	rebind := port.ForceRebindDeviceRequest{DeviceID: dev, FromTenantID: tenant, ToTenantID: uuid.New(), SupportOperator: "op-1"}
	r, err := c.ForceRebindDevice(ctx, rebind)
	require.NoError(t, err)
	assert.Equal(t, rebind, f.asked)
	assert.Equal(t, "KLMNP-QRSTU", r.NewClaimCode)

	found, err := c.FindDeviceBySerial(ctx, port.FindDeviceBySerialRequest{SerialNumber: "SN-5", SupportOperator: "op-1"})
	require.NoError(t, err)
	assert.Equal(t, f.found, found)

	reset := port.ResetClaimCodeRequest{DeviceID: dev, SupportOperator: "op-1", TenantID: tenant}
	code, err := c.ResetClaimCode(ctx, reset)
	require.NoError(t, err)
	assert.Equal(t, reset, f.asked)
	assert.Equal(t, port.ResetClaimCodeResponse{DeviceID: dev, NewClaimCode: "VWXYZ-23456"}, code)

	purge := port.PurgeTenantDataRequest{TenantID: tenant, DataRequestID: uuid.New()}
	p, err := c.PurgeTenantData(ctx, purge)
	require.NoError(t, err)
	assert.Equal(t, purge, f.asked)
	assert.Equal(t, int32(3), p.UnboundDevices)

	list := port.ListBoundDevicesRequest{Page: port.PageRequest{Cursor: dev.String(), Limit: 200}}
	bound, err := c.ListBoundDevices(ctx, list)
	require.NoError(t, err)
	assert.Equal(t, list, f.asked)
	assert.Equal(t, port.ListBoundDevicesResponse{Devices: f.bound, Page: port.PageResponse{NextCursor: "n"}}, bound)

	revoke := provisioningport.RevokeCertificateRequest{DeviceID: dev, CertificateSerialHex: "0a", Reason: "COMPROMISED",
		TenantID: tenant, RequestedByUserID: user}
	rv, err := c.NewProvisioning().RevokeCertificate(ctx, revoke)
	require.NoError(t, err)
	assert.Equal(t, revoke, f.asked)
	assert.Equal(t, []string{"0a"}, rv.RevokedSerialsHex)
	assert.True(t, rv.ClientIDBanned)
}

// Отказ порта доходит до клиента видом ошибки (квота привязки — с
// пределом).
func TestRegistryRoundTrip_ErrorKind(t *testing.T) {
	t.Parallel()
	c := dialRegistry(t, &registry{err: apperr.New(apperr.NotFound, "устройства нет")})
	_, err := c.BindDevice(t.Context(), port.BindDeviceRequest{TenantID: uuid.New(), SerialNumber: "SN"})
	assert.Equal(t, apperr.NotFound, apperr.KindOf(err))
}
