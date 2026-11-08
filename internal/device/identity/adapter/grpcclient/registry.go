package grpcclient

import (
	"context"

	"github.com/google/uuid"

	commonv1 "alveola/gen/alveola/common/v1"
	v1 "alveola/gen/alveola/deviceidentity/v1"
	"alveola/internal/device/identity/adapter/grpcin"
	"alveola/internal/device/identity/port"
	provisioningport "alveola/internal/device/provisioning/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/grpcx"
)

func user(id uuid.UUID) *commonv1.Actor {
	if id == uuid.Nil {
		return nil
	}
	return &commonv1.Actor{Type: commonv1.ActorType_ACTOR_TYPE_USER, Id: &commonv1.Actor_UserId{UserId: id.String()}}
}

func operator(id string) *commonv1.Actor {
	if id == "" {
		return nil
	}
	return &commonv1.Actor{Type: commonv1.ActorType_ACTOR_TYPE_PLATFORM_OPERATOR,
		Id: &commonv1.Actor_SupportOperatorId{SupportOperatorId: id}}
}

func optionalSite(id uuid.UUID) *string {
	if id == uuid.Nil {
		return nil
	}
	s := id.String()
	return &s
}

func decDevice(d *v1.Device) (port.Device, error) { return grpcin.DecDevice(d) }

// BindDevice — порт.
func (c *Client) BindDevice(ctx context.Context, r port.BindDeviceRequest) (port.BindDeviceResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.BindDeviceRequest) *v1.BindDeviceRequest {
		out := &v1.BindDeviceRequest{TenantId: grpcx.IDString(r.TenantID), SerialNumber: r.SerialNumber,
			ClaimCode: r.ClaimCode, Room: r.Room, SiteId: optionalSite(r.SiteID), RequestedBy: user(r.RequestedBy)}
		if r.ClientAddress.IsValid() {
			out.ClientAddress = r.ClientAddress.String()
		}
		return out
	}, c.rpc.BindDevice, func(in *v1.BindDeviceResponse) (port.BindDeviceResponse, error) {
		d, err := decDevice(in.GetDevice())
		return port.BindDeviceResponse{Device: d}, err
	})
}

// UnbindDevice — порт.
func (c *Client) UnbindDevice(ctx context.Context, r port.UnbindDeviceRequest) (port.UnbindDeviceResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.UnbindDeviceRequest) *v1.UnbindDeviceRequest {
		return &v1.UnbindDeviceRequest{DeviceId: grpcx.IDString(r.DeviceID), TenantId: grpcx.IDString(r.TenantID),
			RequestedBy: user(r.RequestedBy)}
	}, c.rpc.UnbindDevice, func(in *v1.UnbindDeviceResponse) (port.UnbindDeviceResponse, error) {
		d, err := decDevice(in.GetDevice())
		return port.UnbindDeviceResponse{Device: d, NewClaimCode: in.GetNewClaimCode()}, err
	})
}

// AssignDeviceToSite — порт.
func (c *Client) AssignDeviceToSite(ctx context.Context, r port.AssignDeviceToSiteRequest) (port.AssignDeviceToSiteResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.AssignDeviceToSiteRequest) *v1.AssignDeviceToSiteRequest {
		return &v1.AssignDeviceToSiteRequest{TenantId: grpcx.IDString(r.TenantID), DeviceId: grpcx.IDString(r.DeviceID),
			SiteId: grpcx.IDString(r.SiteID), ChangedBy: user(r.ChangedByUserID)}
	}, c.rpc.AssignDeviceToSite, func(in *v1.AssignDeviceToSiteResponse) (port.AssignDeviceToSiteResponse, error) {
		d, err := decDevice(in.GetDevice())
		return port.AssignDeviceToSiteResponse{Device: d}, err
	})
}

// DetachDeviceFromSite — порт.
func (c *Client) DetachDeviceFromSite(ctx context.Context, r port.DetachDeviceFromSiteRequest) (port.DetachDeviceFromSiteResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.DetachDeviceFromSiteRequest) *v1.DetachDeviceFromSiteRequest {
		return &v1.DetachDeviceFromSiteRequest{TenantId: grpcx.IDString(r.TenantID), DeviceId: grpcx.IDString(r.DeviceID),
			ChangedBy: user(r.ChangedByUserID)}
	}, c.rpc.DetachDeviceFromSite, func(in *v1.DetachDeviceFromSiteResponse) (port.DetachDeviceFromSiteResponse, error) {
		d, err := decDevice(in.GetDevice())
		return port.DetachDeviceFromSiteResponse{Device: d}, err
	})
}

// CountDevices — порт.
func (c *Client) CountDevices(ctx context.Context, r port.CountDevicesRequest) (port.CountDevicesResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.CountDevicesRequest) *v1.CountDevicesRequest {
		return &v1.CountDevicesRequest{TenantId: grpcx.IDString(r.TenantID), SiteIds: grpcx.IDStrings(r.SiteIDs)}
	}, c.rpc.CountDevices, func(in *v1.CountDevicesResponse) (port.CountDevicesResponse, error) {
		out := port.CountDevicesResponse{BoundCount: in.GetBoundCount()}
		if len(in.GetSiteCounts()) > 0 {
			out.SiteCounts = make(map[uuid.UUID]int32, len(in.GetSiteCounts()))
		}
		for id, n := range in.GetSiteCounts() {
			site, err := grpcx.ParseID(id)
			if err != nil {
				return out, err
			}
			out.SiteCounts[site] = n
		}
		return out, nil
	})
}

// ForceRebindDevice — порт.
func (c *Client) ForceRebindDevice(ctx context.Context, r port.ForceRebindDeviceRequest) (port.ForceRebindDeviceResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.ForceRebindDeviceRequest) *v1.ForceRebindDeviceRequest {
		return &v1.ForceRebindDeviceRequest{DeviceId: grpcx.IDString(r.DeviceID), FromTenantId: grpcx.IDString(r.FromTenantID),
			ToTenantId: grpcx.IDString(r.ToTenantID), SupportOperator: operator(r.SupportOperator)}
	}, c.rpc.ForceRebindDevice, func(in *v1.ForceRebindDeviceResponse) (port.ForceRebindDeviceResponse, error) {
		d, err := decDevice(in.GetDevice())
		return port.ForceRebindDeviceResponse{Device: d, NewClaimCode: in.GetNewClaimCode()}, err
	})
}

// FindDeviceBySerial — порт.
func (c *Client) FindDeviceBySerial(ctx context.Context, r port.FindDeviceBySerialRequest) (port.FindDeviceBySerialResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.FindDeviceBySerialRequest) *v1.FindDeviceBySerialRequest {
		return &v1.FindDeviceBySerialRequest{SerialNumber: r.SerialNumber, SupportOperator: operator(r.SupportOperator)}
	}, c.rpc.FindDeviceBySerial, grpcin.DecFound)
}

// ResetClaimCode — порт; в контракте — DeviceProvisioningService.
func (c *Client) ResetClaimCode(ctx context.Context, r port.ResetClaimCodeRequest) (port.ResetClaimCodeResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.ResetClaimCodeRequest) *v1.ResetClaimCodeRequest {
		return &v1.ResetClaimCodeRequest{DeviceId: grpcx.IDString(r.DeviceID), SupportOperator: operator(r.SupportOperator),
			TenantId: grpcx.IDString(r.TenantID)}
	}, c.prov.ResetClaimCode, func(in *v1.ResetClaimCodeResponse) (port.ResetClaimCodeResponse, error) {
		id, err := grpcx.ParseID(in.GetDeviceId())
		return port.ResetClaimCodeResponse{DeviceID: id, NewClaimCode: in.GetNewClaimCode()}, err
	})
}

// PurgeTenantData — порт.
func (c *Client) PurgeTenantData(ctx context.Context, r port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r port.PurgeTenantDataRequest) *v1.PurgeTenantDataRequest {
		return &v1.PurgeTenantDataRequest{TenantId: grpcx.IDString(r.TenantID), DataRequestId: grpcx.IDString(r.DataRequestID)}
	}, c.rpc.PurgeTenantData, func(in *v1.PurgeTenantDataResponse) (port.PurgeTenantDataResponse, error) {
		return port.PurgeTenantDataResponse{UnboundDevices: in.GetUnboundDevices()}, nil
	})
}

// ListBoundDevices — port.BoundDevices.
func (c *Client) ListBoundDevices(ctx context.Context, r port.ListBoundDevicesRequest) (port.ListBoundDevicesResponse, error) {
	return grpcx.InvokeSystem(ctx, r, func(r port.ListBoundDevicesRequest) *v1.ListBoundDevicesRequest {
		return &v1.ListBoundDevicesRequest{Page: &commonv1.PageRequest{Cursor: r.Page.Cursor, Limit: r.Page.Limit}}
	}, c.rpc.ListBoundDevices, func(in *v1.ListBoundDevicesResponse) (port.ListBoundDevicesResponse, error) {
		out := port.ListBoundDevicesResponse{Devices: make([]port.BoundDevice, 0, len(in.GetDevices())),
			Page: port.PageResponse{NextCursor: in.GetPage().GetNextCursor()}}
		for _, d := range in.GetDevices() {
			var b port.BoundDevice
			if err := grpcx.ParseIDs(grpcx.IDField{Value: d.GetDeviceId(), Into: &b.DeviceID},
				grpcx.IDField{Value: d.GetTenantId(), Into: &b.TenantID},
				grpcx.IDField{Value: d.GetSiteId(), Into: &b.SiteID}); err != nil {
				return out, err
			}
			out.Devices = append(out.Devices, b)
		}
		return out, nil
	})
}

// Provisioning — отзыв сертификата по запросу организации (R1.6.2) через
// сервис devices; то, что нужно Gateway монолита.
type Provisioning struct {
	rpc v1.DeviceProvisioningServiceClient
}

var _ grpcin.Revoker = Provisioning{}

// NewProvisioning — клиент выпуска поверх соединения клиента реестра.
func (c *Client) NewProvisioning() Provisioning { return Provisioning{rpc: c.prov} }

// RevokeCertificate — порт.
func (p Provisioning) RevokeCertificate(ctx context.Context,
	r provisioningport.RevokeCertificateRequest) (provisioningport.RevokeCertificateResponse, error) {
	return grpcx.Invoke(ctx, r.TenantID, r, func(r provisioningport.RevokeCertificateRequest) *v1.RevokeCertificateRequest {
		return &v1.RevokeCertificateRequest{DeviceId: grpcx.IDString(r.DeviceID), CertificateSerialHex: r.CertificateSerialHex,
			Reason:      v1.RevocationReason(grpcin.Prefixed(v1.RevocationReason_value, grpcin.ReasonPrefix, r.Reason)),
			RequestedBy: user(r.RequestedByUserID), TenantId: grpcx.IDString(r.TenantID)}
	}, p.rpc.RevokeCertificate, func(in *v1.RevokeCertificateResponse) (provisioningport.RevokeCertificateResponse, error) {
		return provisioningport.RevokeCertificateResponse{RevokedSerialsHex: in.GetRevokedSerialsHex(),
			RevokedAt: grpcx.Time(in.GetRevokedAt()), ActiveSessionTerminated: in.GetActiveSessionTerminated(),
			ClientIDBanned: in.GetClientIdBanned(), EffectiveAt: grpcx.Time(in.GetEffectiveAt()),
			FactoryCertDenylisted: in.GetFactoryCertDenylisted()}, nil
	})
}

// Locator — принадлежность устройства площадке для встроенной реализации
// решений о доступе (authz.Locators) через сервис devices (R2.5.5):
// карточка устройства организации; нет устройства — нет и места, как у
// модуля в процессе (FR-51).
func (c *Client) Locator() authz.ResourceLocator { return locator{c} }

type locator struct{ c *Client }

func (l locator) Locate(ctx context.Context, tenantID uuid.UUID, r authz.Resource) (authz.Placement, bool, error) {
	if r.Type != authz.ResourceDevice || tenantID == uuid.Nil {
		return authz.Placement{}, false, nil
	}
	id, err := uuid.Parse(r.ID)
	if err != nil {
		return authz.Placement{}, false, nil //nolint:nilerr // неразбираемый идентификатор — устройства нет
	}
	resp, err := l.c.GetDevice(ctx, port.GetDeviceRequest{DeviceID: id, TenantID: tenantID})
	if apperr.Is(err, apperr.NotFound) {
		return authz.Placement{}, false, nil
	}
	if err != nil {
		return authz.Placement{}, false, err
	}
	return authz.Placement{SiteID: resp.Device.SiteID}, true, nil
}
