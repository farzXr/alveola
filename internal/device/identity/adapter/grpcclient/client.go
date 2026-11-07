// Package grpcclient — часть порта Device Identity вызовами gRPC (R2.5.3):
// то, что нужно выделенным сервисам телеметрии. Полная реализация порта —
// с выделением Device Identity (R2.5.5).
package grpcclient

import (
	"context"
	"fmt"

	"google.golang.org/grpc"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/deviceidentity/v1"
	"alveola/internal/device/identity/adapter/grpcin"
	"alveola/internal/device/identity/port"
	"alveola/internal/platform/config"
	"alveola/internal/platform/grpcx"
)

var _ grpcin.Devices = (*Client)(nil)

// Client — часть порта поверх соединения с Device Identity.
type Client struct {
	rpc v1.DeviceRegistryServiceClient
}

// New — клиент поверх готового соединения.
func New(conn grpc.ClientConnInterface) *Client {
	return &Client{rpc: v1.NewDeviceRegistryServiceClient(conn)}
}

// Dial — соединение с Device Identity и клиент поверх него. Все три метода
// — чтения и повторяются при обрыве.
func Dial(addr string, cfg config.GRPC) (*Client, func(), error) {
	conn, err := grpcx.Dial(addr, cfg, v1.DeviceRegistryService_ServiceDesc.ServiceName,
		"ResolveDevice", "ResolveDevices", "ListDevices")
	if err != nil {
		return nil, nil, fmt.Errorf("соединение с Device Identity: %w", err)
	}
	return New(conn), func() {
		_ = conn.Close() //nolint:errcheck // остановка процесса: вызовы завершены, ошибку некому обработать
	}, nil
}

// ResolveDevice — порт.
func (c *Client) ResolveDevice(ctx context.Context, r port.ResolveDeviceRequest) (port.ResolveDeviceResponse, error) {
	return grpcx.InvokeSystem(ctx, r, encResolveDevice, c.rpc.ResolveDevice, grpcin.DecResolution)
}

// ResolveDevices — порт.
func (c *Client) ResolveDevices(ctx context.Context, r port.ResolveDevicesRequest) (port.ResolveDevicesResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.ResolveDevicesRequest) *v1.ResolveDevicesRequest {
		out := &v1.ResolveDevicesRequest{Devices: make([]*v1.ResolveDeviceRequest, 0, len(r.Devices))}
		for _, d := range r.Devices {
			out.Devices = append(out.Devices, encResolveDevice(d))
		}
		return out
	}, c.rpc.ResolveDevices, func(in *v1.ResolveDevicesResponse) (port.ResolveDevicesResponse, error) {
		out := port.ResolveDevicesResponse{Results: make([]port.ResolveDeviceResponse, 0, len(in.GetResults()))}
		for _, res := range in.GetResults() {
			r, err := grpcin.DecResolution(res)
			if err != nil {
				return out, err
			}
			out.Results = append(out.Results, r)
		}
		if len(out.Results) != len(r.Devices) {
			return out, fmt.Errorf("deviceidentity: ответов %d на %d устройств", len(out.Results), len(r.Devices))
		}
		return out, nil
	})
}

// ListDevices — порт.
func (c *Client) ListDevices(ctx context.Context, r port.ListDevicesRequest) (port.ListDevicesResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.ListDevicesRequest) *v1.ListDevicesRequest {
		return &v1.ListDevicesRequest{TenantId: grpcx.IDString(r.TenantID),
			SiteFilter: &commonv1.SiteFilter{SiteIds: grpcx.IDStrings(r.SiteFilter.SiteIDs),
				IncludeUnassigned: r.SiteFilter.IncludeUnassigned},
			Page: &commonv1.PageRequest{Cursor: r.Page.Cursor, Limit: r.Page.Limit}}
	}, c.rpc.ListDevices, decListDevices)
}

func encResolveDevice(r port.ResolveDeviceRequest) *v1.ResolveDeviceRequest {
	return &v1.ResolveDeviceRequest{DeviceId: grpcx.IDString(r.DeviceID), CertificateSerialHex: r.CertificateSerialHex}
}

func decListDevices(in *v1.ListDevicesResponse) (port.ListDevicesResponse, error) {
	out := port.ListDevicesResponse{Devices: make([]port.Device, 0, len(in.GetDevices())),
		Page: port.PageResponse{NextCursor: in.GetPage().GetNextCursor()}}
	for _, d := range in.GetDevices() {
		pd := port.Device{SerialNumber: d.GetSerialNumber(), Room: d.GetRoom(), Status: grpcin.Statuses.Port(d.GetStatus()),
			BindingGeneration: d.GetBindingGeneration(), RequestedTelemetryIntervalSec: d.GetRequestedTelemetryIntervalSec(),
			ReportedTelemetryIntervalSec: d.GetReportedTelemetryIntervalSec(), ProvisionedAt: grpcx.Time(d.GetProvisionedAt()),
			BoundAt: grpcx.Time(d.GetBoundAt()), UnboundAt: grpcx.Time(d.GetUnboundAt())}
		var err error
		if pd.DeviceID, err = grpcx.ParseID(d.GetDeviceId()); err != nil {
			return out, err
		}
		if d.GetTenantId() != "" {
			if pd.TenantID, err = grpcx.ParseID(d.GetTenantId()); err != nil {
				return out, err
			}
		}
		if d.GetSiteId() != "" {
			if pd.SiteID, err = grpcx.ParseID(d.GetSiteId()); err != nil {
				return out, err
			}
		}
		out.Devices = append(out.Devices, pd)
	}
	return out, nil
}
