// Package grpcclient — порты Device Identity и Device Provisioning
// вызовами gRPC (R2.5.3–R2.5.5): реестр целиком (deviceport.DeviceRegistry),
// перечень привязанных устройств для засева индекса обхода
// (deviceport.BoundDevices) и отзыв сертификата по запросу организации
// (Provisioning). Перевыпуск кода привязки порта реестра в контракте — у
// DeviceProvisioningService; клиент держит оба вызова на одном соединении.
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

var (
	_ grpcin.Devices    = (*Client)(nil)
	_ port.BoundDevices = (*Client)(nil)
)

// Client — порт реестра поверх соединения с сервисом devices.
type Client struct {
	rpc  v1.DeviceRegistryServiceClient
	prov v1.DeviceProvisioningServiceClient
}

// New — клиент поверх готового соединения.
func New(conn grpc.ClientConnInterface) *Client {
	return &Client{rpc: v1.NewDeviceRegistryServiceClient(conn), prov: v1.NewDeviceProvisioningServiceClient(conn)}
}

// Dial — соединение с Device Identity и клиент поверх него. Повторяются при
// обрыве только чтения: изменяющие вызовы повторяет вызывающий с ключом
// идемпотентности (Gateway, планировщик).
func Dial(addr string, cfg config.GRPC) (*Client, func(), error) {
	conn, err := grpcx.Dial(addr, cfg, v1.DeviceRegistryService_ServiceDesc.ServiceName,
		"ResolveDevice", "ResolveDevices", "ListDevices", "GetDevice", "CountDevices", "FindDeviceBySerial",
		"ListBoundDevices")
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

// GetDevice — порт.
func (c *Client) GetDevice(ctx context.Context, r port.GetDeviceRequest) (port.GetDeviceResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.GetDeviceRequest) *v1.GetDeviceRequest {
		return &v1.GetDeviceRequest{DeviceId: grpcx.IDString(r.DeviceID), TenantId: grpcx.IDString(r.TenantID)}
	}, c.rpc.GetDevice, func(in *v1.GetDeviceResponse) (port.GetDeviceResponse, error) {
		d, err := grpcin.DecDevice(in.GetDevice())
		return port.GetDeviceResponse{Device: d}, err
	})
}

func decListDevices(in *v1.ListDevicesResponse) (port.ListDevicesResponse, error) {
	out := port.ListDevicesResponse{Devices: make([]port.Device, 0, len(in.GetDevices())),
		Page: port.PageResponse{NextCursor: in.GetPage().GetNextCursor()}}
	for _, d := range in.GetDevices() {
		pd, err := grpcin.DecDevice(d)
		if err != nil {
			return out, err
		}
		out.Devices = append(out.Devices, pd)
	}
	return out, nil
}
