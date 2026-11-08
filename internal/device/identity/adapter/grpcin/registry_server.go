package grpcin

import (
	"context"
	"net/netip"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/grpc"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/deviceidentity/v1"
	"alveola/internal/device/identity/port"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/grpcx"
)

// BindDevice — RPC.
func (s *Server) BindDevice(ctx context.Context, in *v1.BindDeviceRequest) (*v1.BindDeviceResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.BindDeviceRequest) (port.BindDeviceRequest, error) {
		out := port.BindDeviceRequest{SerialNumber: in.GetSerialNumber(), ClaimCode: in.GetClaimCode(), Room: in.GetRoom()}
		if a := in.GetClientAddress(); a != "" {
			addr, err := netip.ParseAddr(a)
			if err != nil {
				return out, apperr.Wrap(apperr.Invalid, err)
			}
			out.ClientAddress = addr
		}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetSiteId(), Into: &out.SiteID},
			grpcx.IDField{Value: in.GetRequestedBy().GetUserId(), Into: &out.RequestedBy})
		return out, err
	}, func(r port.BindDeviceRequest) uuid.UUID { return r.TenantID }, s.devices.BindDevice,
		func(r port.BindDeviceResponse) *v1.BindDeviceResponse {
			return &v1.BindDeviceResponse{Device: EncDevice(&r.Device)}
		})
}

// UnbindDevice — RPC.
func (s *Server) UnbindDevice(ctx context.Context, in *v1.UnbindDeviceRequest) (*v1.UnbindDeviceResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.UnbindDeviceRequest) (port.UnbindDeviceRequest, error) {
		var out port.UnbindDeviceRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetRequestedBy().GetUserId(), Into: &out.RequestedBy})
		return out, err
	}, func(r port.UnbindDeviceRequest) uuid.UUID { return r.TenantID }, s.devices.UnbindDevice,
		func(r port.UnbindDeviceResponse) *v1.UnbindDeviceResponse {
			return &v1.UnbindDeviceResponse{Device: EncDevice(&r.Device), NewClaimCode: r.NewClaimCode}
		})
}

// AssignDeviceToSite — RPC.
func (s *Server) AssignDeviceToSite(ctx context.Context, in *v1.AssignDeviceToSiteRequest) (*v1.AssignDeviceToSiteResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.AssignDeviceToSiteRequest) (port.AssignDeviceToSiteRequest, error) {
		var out port.AssignDeviceToSiteRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID},
			grpcx.IDField{Value: in.GetSiteId(), Into: &out.SiteID},
			grpcx.IDField{Value: in.GetChangedBy().GetUserId(), Into: &out.ChangedByUserID})
		return out, err
	}, func(r port.AssignDeviceToSiteRequest) uuid.UUID { return r.TenantID }, s.devices.AssignDeviceToSite,
		func(r port.AssignDeviceToSiteResponse) *v1.AssignDeviceToSiteResponse {
			return &v1.AssignDeviceToSiteResponse{Device: EncDevice(&r.Device)}
		})
}

// DetachDeviceFromSite — RPC.
func (s *Server) DetachDeviceFromSite(ctx context.Context, in *v1.DetachDeviceFromSiteRequest) (*v1.DetachDeviceFromSiteResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.DetachDeviceFromSiteRequest) (port.DetachDeviceFromSiteRequest, error) {
		var out port.DetachDeviceFromSiteRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID},
			grpcx.IDField{Value: in.GetChangedBy().GetUserId(), Into: &out.ChangedByUserID})
		return out, err
	}, func(r port.DetachDeviceFromSiteRequest) uuid.UUID { return r.TenantID }, s.devices.DetachDeviceFromSite,
		func(r port.DetachDeviceFromSiteResponse) *v1.DetachDeviceFromSiteResponse {
			return &v1.DetachDeviceFromSiteResponse{Device: EncDevice(&r.Device)}
		})
}

// CountDevices — RPC.
func (s *Server) CountDevices(ctx context.Context, in *v1.CountDevicesRequest) (*v1.CountDevicesResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.CountDevicesRequest) (port.CountDevicesRequest, error) {
		var out port.CountDevicesRequest
		if err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID}); err != nil {
			return out, err
		}
		for _, id := range in.GetSiteIds() {
			site, err := grpcx.ParseID(id)
			if err != nil {
				return out, err
			}
			out.SiteIDs = append(out.SiteIDs, site)
		}
		return out, nil
	}, func(r port.CountDevicesRequest) uuid.UUID { return r.TenantID }, s.devices.CountDevices,
		func(r port.CountDevicesResponse) *v1.CountDevicesResponse {
			out := &v1.CountDevicesResponse{BoundCount: r.BoundCount, SiteCounts: make(map[string]int32, len(r.SiteCounts))}
			for id, n := range r.SiteCounts {
				out.SiteCounts[id.String()] = n
			}
			return out
		})
}

// ForceRebindDevice — RPC (сотрудник платформы, без x-tenant-id).
func (s *Server) ForceRebindDevice(ctx context.Context, in *v1.ForceRebindDeviceRequest) (*v1.ForceRebindDeviceResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.ForceRebindDeviceRequest) (port.ForceRebindDeviceRequest, error) {
		out := port.ForceRebindDeviceRequest{SupportOperator: in.GetSupportOperator().GetSupportOperatorId()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID},
			grpcx.IDField{Value: in.GetFromTenantId(), Into: &out.FromTenantID},
			grpcx.IDField{Value: in.GetToTenantId(), Into: &out.ToTenantID})
		return out, err
	}, s.devices.ForceRebindDevice, func(r port.ForceRebindDeviceResponse) *v1.ForceRebindDeviceResponse {
		return &v1.ForceRebindDeviceResponse{Device: EncDevice(&r.Device), NewClaimCode: r.NewClaimCode}
	})
}

// FindDeviceBySerial — RPC (сотрудник платформы, без x-tenant-id).
func (s *Server) FindDeviceBySerial(ctx context.Context, in *v1.FindDeviceBySerialRequest) (*v1.FindDeviceBySerialResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.FindDeviceBySerialRequest) (port.FindDeviceBySerialRequest, error) {
		return port.FindDeviceBySerialRequest{SerialNumber: in.GetSerialNumber(),
			SupportOperator: in.GetSupportOperator().GetSupportOperatorId()}, nil
	}, s.devices.FindDeviceBySerial, EncFound)
}

// PurgeTenantData — RPC.
func (s *Server) PurgeTenantData(ctx context.Context, in *v1.PurgeTenantDataRequest) (*v1.PurgeTenantDataResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.PurgeTenantDataRequest) (port.PurgeTenantDataRequest, error) {
		var out port.PurgeTenantDataRequest
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetDataRequestId(), Into: &out.DataRequestID})
		return out, err
	}, func(r port.PurgeTenantDataRequest) uuid.UUID { return r.TenantID }, s.devices.PurgeTenantData,
		func(r port.PurgeTenantDataResponse) *v1.PurgeTenantDataResponse {
			return &v1.PurgeTenantDataResponse{UnboundDevices: r.UnboundDevices}
		})
}

// ListBoundDevices — RPC (поперёк организаций, без x-tenant-id; И-8).
func (s *Server) ListBoundDevices(ctx context.Context, in *v1.ListBoundDevicesRequest) (*v1.ListBoundDevicesResponse, error) {
	if s.bound == nil {
		return s.UnimplementedDeviceRegistryServiceServer.ListBoundDevices(ctx, in)
	}
	return grpcx.HandleSystem(ctx, in, func(in *v1.ListBoundDevicesRequest) (port.ListBoundDevicesRequest, error) {
		return port.ListBoundDevicesRequest{Page: port.PageRequest{Cursor: in.GetPage().GetCursor(),
			Limit: in.GetPage().GetLimit()}}, nil
	}, s.bound.ListBoundDevices, func(r port.ListBoundDevicesResponse) *v1.ListBoundDevicesResponse {
		out := &v1.ListBoundDevicesResponse{Devices: make([]*v1.BoundDevice, 0, len(r.Devices)),
			Page: &commonv1.PageResponse{NextCursor: r.Page.NextCursor}}
		for _, d := range r.Devices {
			out.Devices = append(out.Devices, &v1.BoundDevice{DeviceId: grpcx.IDString(d.DeviceID),
				TenantId: grpcx.IDString(d.TenantID), SiteId: grpcx.IDString(d.SiteID)})
		}
		return out
	})
}

// EncFound — ответ диагностического поиска в контракте (общий с клиентом).
func EncFound(r port.FindDeviceBySerialResponse) *v1.FindDeviceBySerialResponse {
	out := &v1.FindDeviceBySerialResponse{Device: EncDevice(&r.Device), TenantName: r.TenantName,
		ClaimLockedUntil: grpcx.Timestamp(r.ClaimLockedUntil)}
	if c := r.Certificate; c != nil {
		out.Certificate = &v1.GetCertificateStatusResponse{CertificateSerialHex: c.CertificateSerialHex,
			DeviceId: grpcx.IDString(r.Device.DeviceID),
			State:    v1.CertificateState(Prefixed(v1.CertificateState_value, certStatePrefix, c.State)),
			RevocationReason: v1.RevocationReason(Prefixed(v1.RevocationReason_value, ReasonPrefix,
				c.RevocationReason)),
			IssuedAt: grpcx.Timestamp(c.IssuedAt), ExpiresAt: grpcx.Timestamp(c.ExpiresAt),
			RevokedAt: grpcx.Timestamp(c.RevokedAt)}
	}
	for _, f := range r.RecentFailures {
		out.RecentFailures = append(out.RecentFailures, &v1.RecentFailure{
			FailureClass: commonv1.FailureClass(Prefixed(commonv1.FailureClass_value, failurePrefix, f.FailureClass)),
			OccurredAt:   grpcx.Timestamp(f.OccurredAt), Count: f.Count})
	}
	return out
}

// DecFound — ответ диагностического поиска в типах порта (общий с
// клиентом).
func DecFound(in *v1.FindDeviceBySerialResponse) (port.FindDeviceBySerialResponse, error) {
	d, err := DecDevice(in.GetDevice())
	if err != nil {
		return port.FindDeviceBySerialResponse{}, err
	}
	out := port.FindDeviceBySerialResponse{Device: d, TenantName: in.GetTenantName(),
		ClaimLockedUntil: grpcx.Time(in.GetClaimLockedUntil())}
	if c := in.GetCertificate(); c != nil {
		out.Certificate = &port.CertificateStatus{CertificateSerialHex: c.GetCertificateSerialHex(),
			State:            Unprefixed(c.GetState().String(), certStatePrefix),
			RevocationReason: Unprefixed(c.GetRevocationReason().String(), ReasonPrefix),
			IssuedAt:         grpcx.Time(c.GetIssuedAt()), ExpiresAt: grpcx.Time(c.GetExpiresAt()),
			RevokedAt: grpcx.Time(c.GetRevokedAt())}
	}
	for _, f := range in.GetRecentFailures() {
		out.RecentFailures = append(out.RecentFailures, port.RecentFailure{
			FailureClass: Unprefixed(f.GetFailureClass().String(), failurePrefix),
			OccurredAt:   grpcx.Time(f.GetOccurredAt()), Count: f.GetCount()})
	}
	return out, nil
}

// Префиксы перечислений контракта: в портах значения — имена без
// префикса (CertificateState, RevocationReason, FailureClass).
const (
	certStatePrefix = "CERTIFICATE_STATE_"
	// ReasonPrefix — RevocationReason (общий с сервером выпуска).
	ReasonPrefix  = "REVOCATION_REASON_"
	failurePrefix = "FAILURE_CLASS_"
)

// Prefixed — значение перечисления контракта по имени порта; неизвестное и
// пустое — 0 (UNSPECIFIED).
func Prefixed(values map[string]int32, prefix, name string) int32 {
	if name == "" {
		return 0
	}
	return values[prefix+name]
}

// Unprefixed — имя порта по имени значения контракта; UNSPECIFIED —
// пустая строка.
func Unprefixed(name, prefix string) string {
	v := strings.TrimPrefix(name, prefix)
	if v == "UNSPECIFIED" {
		return ""
	}
	return v
}

// ProvisioningServer — DeviceProvisioningService: отзыв сертификата по
// запросу организации (R1.6.2) и перевыпуск кода привязки консолью
// поддержки (порт реестра). Выпуск и ротация — только на точке входа
// устройств.
type ProvisioningServer struct {
	v1.UnimplementedDeviceProvisioningServiceServer

	revoker Revoker
	devices Devices
}

// NewProvisioning собирает сервер выпуска.
func NewProvisioning(revoker Revoker, devices Devices) *ProvisioningServer {
	return &ProvisioningServer{revoker: revoker, devices: devices}
}

// Register регистрирует сервер.
func (s *ProvisioningServer) Register(r grpc.ServiceRegistrar) {
	v1.RegisterDeviceProvisioningServiceServer(r, s)
}

// ResetClaimCode — RPC (сотрудник платформы, без x-tenant-id).
func (s *ProvisioningServer) ResetClaimCode(ctx context.Context, in *v1.ResetClaimCodeRequest) (*v1.ResetClaimCodeResponse, error) {
	return grpcx.HandleSystem(ctx, in, func(in *v1.ResetClaimCodeRequest) (port.ResetClaimCodeRequest, error) {
		out := port.ResetClaimCodeRequest{SupportOperator: in.GetSupportOperator().GetSupportOperatorId()}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID})
		return out, err
	}, s.devices.ResetClaimCode, func(r port.ResetClaimCodeResponse) *v1.ResetClaimCodeResponse {
		return &v1.ResetClaimCodeResponse{DeviceId: grpcx.IDString(r.DeviceID), NewClaimCode: r.NewClaimCode}
	})
}

// Revoker — отзыв сертификата (provisioningport.DeviceProvisioning).
type Revoker interface {
	RevokeCertificate(ctx context.Context, req provisioningport.RevokeCertificateRequest) (provisioningport.RevokeCertificateResponse, error)
}

// RevokeCertificate — RPC: отзыв по запросу организации (R1.6.2).
func (s *ProvisioningServer) RevokeCertificate(ctx context.Context, in *v1.RevokeCertificateRequest) (*v1.RevokeCertificateResponse, error) {
	return grpcx.Handle(ctx, in, func(in *v1.RevokeCertificateRequest) (provisioningport.RevokeCertificateRequest, error) {
		out := provisioningport.RevokeCertificateRequest{CertificateSerialHex: in.GetCertificateSerialHex(),
			Reason: Unprefixed(in.GetReason().String(), ReasonPrefix)}
		err := grpcx.ParseIDs(grpcx.IDField{Value: in.GetDeviceId(), Into: &out.DeviceID},
			grpcx.IDField{Value: in.GetTenantId(), Into: &out.TenantID},
			grpcx.IDField{Value: in.GetRequestedBy().GetUserId(), Into: &out.RequestedByUserID})
		return out, err
	}, func(r provisioningport.RevokeCertificateRequest) uuid.UUID { return r.TenantID }, s.revoker.RevokeCertificate,
		EncRevoked)
}

// EncRevoked — ответ отзыва в контракте.
func EncRevoked(r provisioningport.RevokeCertificateResponse) *v1.RevokeCertificateResponse {
	return &v1.RevokeCertificateResponse{RevokedSerialsHex: r.RevokedSerialsHex, RevokedAt: grpcx.Timestamp(r.RevokedAt),
		ActiveSessionTerminated: r.ActiveSessionTerminated, ClientIdBanned: r.ClientIDBanned,
		EffectiveAt: grpcx.Timestamp(r.EffectiveAt), FactoryCertDenylisted: r.FactoryCertDenylisted}
}
