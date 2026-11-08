// Package grpcin — серверы alveola.deviceidentity.v1.DeviceRegistryService
// и DeviceProvisioningService поверх портов модулей Device Identity и
// Device Provisioning (R2.5.3–R2.5.5). Реестр — все методы порта и
// перечень привязанных устройств для засева индекса обхода Device Runtime
// (ListBoundDevices); выпуск — отзыв, состояние сертификата и перевыпуск
// кода привязки. Выпуск и ротация сертификата устройством — только на
// точке входа устройств сервиса devices (mTLS, R1.1.2): по gRPC их не
// вызывает никто.
package grpcin

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"google.golang.org/grpc"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/deviceidentity/v1"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/grpcx"
)

// Devices — порт реестра (deviceport.DeviceRegistry).
type Devices interface {
	port.DeviceRegistry
}

// Server — реализация контракта реестра поверх порта.
type Server struct {
	v1.UnimplementedDeviceRegistryServiceServer

	devices Devices
	bound   port.BoundDevices
}

// New собирает сервер. bound — перечень привязанных устройств для засева
// индекса обхода; nil — ListBoundDevices не обслуживается (UNIMPLEMENTED).
func New(devices Devices, bound port.BoundDevices) *Server {
	return &Server{devices: devices, bound: bound}
}

// Register регистрирует сервер в общем gRPC-сервере процесса.
func (s *Server) Register(r grpc.ServiceRegistrar) { v1.RegisterDeviceRegistryServiceServer(r, s) }

func method(service, name string) string { return "/" + service + "/" + name }

// SystemMethods — методы без x-tenant-id (grpcx.WithoutTenant):
// организацию устройства здесь и определяют (строка И-4 реестра служебных
// доступов), операции консоли поддержки — сотрудник платформы вне
// организации (И-2), перечень привязанных устройств — поперёк организаций
// (И-8).
var SystemMethods = []string{
	method(v1.DeviceRegistryService_ServiceDesc.ServiceName, "ResolveDevice"),
	method(v1.DeviceRegistryService_ServiceDesc.ServiceName, "ResolveDevices"),
	method(v1.DeviceRegistryService_ServiceDesc.ServiceName, "FindDeviceBySerial"),
	method(v1.DeviceRegistryService_ServiceDesc.ServiceName, "ForceRebindDevice"),
	method(v1.DeviceRegistryService_ServiceDesc.ServiceName, "ListBoundDevices"),
	method(v1.DeviceProvisioningService_ServiceDesc.ServiceName, "ResetClaimCode"),
}

// ResolveDevice — RPC.
func (s *Server) ResolveDevice(ctx context.Context, in *v1.ResolveDeviceRequest) (*v1.ResolveDeviceResponse, error) {
	return grpcx.HandleSystem(ctx, in, decResolveDevice, s.devices.ResolveDevice, EncResolution)
}

// ResolveDevices — RPC.
func (s *Server) ResolveDevices(ctx context.Context, in *v1.ResolveDevicesRequest) (*v1.ResolveDevicesResponse, error) {
	return grpcx.HandleSystem(ctx, in, decResolveDevices, s.devices.ResolveDevices,
		func(r port.ResolveDevicesResponse) *v1.ResolveDevicesResponse {
			out := &v1.ResolveDevicesResponse{Results: make([]*v1.ResolveDeviceResponse, 0, len(r.Results))}
			for _, res := range r.Results {
				out.Results = append(out.Results, EncResolution(res))
			}
			return out
		})
}

// ListDevices — RPC.
func (s *Server) ListDevices(ctx context.Context, in *v1.ListDevicesRequest) (*v1.ListDevicesResponse, error) {
	return grpcx.Handle(ctx, in, decListDevices, func(r port.ListDevicesRequest) uuid.UUID { return r.TenantID },
		s.devices.ListDevices, encListDevices)
}

// GetDevice — RPC.
func (s *Server) GetDevice(ctx context.Context, in *v1.GetDeviceRequest) (*v1.GetDeviceResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.GetDeviceRequest) (port.GetDeviceRequest, error) {
		var out port.GetDeviceRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, func(r port.GetDeviceRequest) uuid.UUID { return r.TenantID }, s.devices.GetDevice,
		func(r port.GetDeviceResponse) *v1.GetDeviceResponse {
			return &v1.GetDeviceResponse{Device: EncDevice(&r.Device)}
		})
}

func decResolveDevice(in *v1.ResolveDeviceRequest) (port.ResolveDeviceRequest, error) {
	out := port.ResolveDeviceRequest{CertificateSerialHex: in.GetCertificateSerialHex()}
	err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID})
	return out, err
}

func decResolveDevices(in *v1.ResolveDevicesRequest) (port.ResolveDevicesRequest, error) {
	out := port.ResolveDevicesRequest{Devices: make([]port.ResolveDeviceRequest, 0, len(in.GetDevices()))}
	for _, d := range in.GetDevices() {
		r, err := decResolveDevice(d)
		if err != nil {
			return out, err
		}
		out.Devices = append(out.Devices, r)
	}
	return out, nil
}

// EncResolution — ответ разрешения в контракте (общий с клиентом).
func EncResolution(r port.ResolveDeviceResponse) *v1.ResolveDeviceResponse {
	return &v1.ResolveDeviceResponse{Valid: r.Valid, TenantId: grpcx.IDString(r.TenantID),
		SiteId: grpcx.IDString(r.SiteID), Room: r.Room, RetentionDays: r.RetentionDays,
		BindingGeneration: r.BindingGeneration, Failure: Failures.Wire(r.Failure), CacheTtlSeconds: r.CacheTTLSeconds}
}

// DecResolution — ответ разрешения в типах порта (общий с клиентом).
func DecResolution(in *v1.ResolveDeviceResponse) (port.ResolveDeviceResponse, error) {
	out := port.ResolveDeviceResponse{Valid: in.GetValid(), Room: in.GetRoom(), RetentionDays: in.GetRetentionDays(),
		BindingGeneration: in.GetBindingGeneration(), Failure: Failures.Port(in.GetFailure()),
		CacheTTLSeconds: in.GetCacheTtlSeconds()}
	var err error
	if out.TenantID, err = optionalID(in.GetTenantId()); err != nil {
		return out, err
	}
	out.SiteID, err = optionalID(in.GetSiteId())
	return out, err
}

func optionalID(s string) (uuid.UUID, error) {
	if s == "" {
		return uuid.Nil, nil
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, fmt.Errorf("идентификатор в ответе Device Identity: %w", err)
	}
	return id, nil
}

func decListDevices(in *v1.ListDevicesRequest) (port.ListDevicesRequest, error) {
	out := port.ListDevicesRequest{Page: port.PageRequest{Cursor: in.GetPage().GetCursor(), Limit: in.GetPage().GetLimit()},
		SiteFilter: port.SiteFilter{IncludeUnassigned: in.GetSiteFilter().GetIncludeUnassigned()}}
	if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID}); err != nil {
		return out, err
	}
	for _, s := range in.GetSiteFilter().GetSiteIds() {
		id, err := grpcx.ParseID(s)
		if err != nil {
			return out, err
		}
		out.SiteFilter.SiteIDs = append(out.SiteFilter.SiteIDs, id)
	}
	return out, nil
}

func encListDevices(r port.ListDevicesResponse) *v1.ListDevicesResponse {
	out := &v1.ListDevicesResponse{Devices: make([]*v1.Device, 0, len(r.Devices)),
		Page: &commonv1.PageResponse{NextCursor: r.Page.NextCursor}}
	for i := range r.Devices {
		out.Devices = append(out.Devices, EncDevice(&r.Devices[i]))
	}
	return out
}

// EncDevice — карточка устройства в контракте (общая с клиентом).
func EncDevice(d *port.Device) *v1.Device {
	w := &v1.Device{DeviceId: grpcx.IDString(d.DeviceID), TenantId: grpcx.IDString(d.TenantID),
		SerialNumber: d.SerialNumber, Room: d.Room, Status: Statuses.Wire(d.Status),
		ProvisionedAt: grpcx.Timestamp(d.ProvisionedAt), BoundAt: grpcx.Timestamp(d.BoundAt),
		UnboundAt: grpcx.Timestamp(d.UnboundAt), SiteId: grpcx.IDString(d.SiteID),
		BindingGeneration: d.BindingGeneration, RequestedTelemetryIntervalSec: d.RequestedTelemetryIntervalSec}
	if d.ReportedTelemetryIntervalSec != 0 {
		v := d.ReportedTelemetryIntervalSec
		w.ReportedTelemetryIntervalSec = &v
	}
	return w
}

// DecDevice — карточка устройства в типах порта (общая с клиентом).
func DecDevice(d *v1.Device) (port.Device, error) {
	pd := port.Device{SerialNumber: d.GetSerialNumber(), Room: d.GetRoom(), Status: Statuses.Port(d.GetStatus()),
		BindingGeneration: d.GetBindingGeneration(), RequestedTelemetryIntervalSec: d.GetRequestedTelemetryIntervalSec(),
		ReportedTelemetryIntervalSec: d.GetReportedTelemetryIntervalSec(), ProvisionedAt: grpcx.Time(d.GetProvisionedAt()),
		BoundAt: grpcx.Time(d.GetBoundAt()), UnboundAt: grpcx.Time(d.GetUnboundAt())}
	var err error
	if pd.DeviceID, err = grpcx.ParseID(d.GetDeviceId()); err != nil {
		return pd, err
	}
	if pd.TenantID, err = optionalID(d.GetTenantId()); err != nil {
		return pd, err
	}
	pd.SiteID, err = optionalID(d.GetSiteId())
	return pd, err
}

// Перечисления контракта, общие с клиентом (grpcclient).
var (
	Statuses = grpcx.NewEnum(map[port.DeviceStatus]v1.DeviceStatus{
		port.DeviceStatusProvisioned: v1.DeviceStatus_DEVICE_STATUS_PROVISIONED,
		port.DeviceStatusBound:       v1.DeviceStatus_DEVICE_STATUS_BOUND,
		port.DeviceStatusUnbound:     v1.DeviceStatus_DEVICE_STATUS_UNBOUND,
		port.DeviceStatusBlocked:     v1.DeviceStatus_DEVICE_STATUS_BLOCKED,
	})
	Failures = grpcx.NewEnum(map[port.FailureClass]commonv1.FailureClass{
		port.FailureNone:            commonv1.FailureClass_FAILURE_CLASS_UNSPECIFIED,
		port.FailureDeviceUnknown:   commonv1.FailureClass_FAILURE_CLASS_DEVICE_UNKNOWN,
		port.FailureDeviceUnbound:   commonv1.FailureClass_FAILURE_CLASS_DEVICE_UNBOUND,
		port.FailureDeviceBlocked:   commonv1.FailureClass_FAILURE_CLASS_DEVICE_BLOCKED,
		port.FailureTenantSuspended: commonv1.FailureClass_FAILURE_CLASS_TENANT_SUSPENDED,
		port.FailureTenantBlocked:   commonv1.FailureClass_FAILURE_CLASS_TENANT_BLOCKED,
	})
)
