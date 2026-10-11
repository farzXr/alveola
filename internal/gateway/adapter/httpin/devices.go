package httpin

import (
	"context"

	"github.com/google/uuid"

	"alveola/api"
	deviceport "alveola/internal/device/identity/port"
	"alveola/internal/gateway/app/tenantctx"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	"alveola/internal/platform/httpx"
)

// BindDevice — POST /organizations/{orgId}/devices: привязка
// спровизионированного устройства по серийному номеру и коду привязки с
// корпуса (FR-14, FR-15; US-302; x-required-permission
// organization.administer — Owner и Admin). Нет устройства, оно уже
// привязано, код неверен или попытки заблокированы (FR-14a, R0.5.3) —
// один ответ 404 (FR-51), исчерпан предел устройств тарифа — 429
// quota-exceeded с полем quota.
func (s *Server) BindDevice(ctx context.Context, req api.BindDeviceRequestObject) (api.BindDeviceResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermAdminister)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.Wrap(apperr.BadRequest, errNoBody)
	}
	// Пользователь и адрес обратившегося — измерения ограничения попыток
	// (FR-14a, R0.5.3); адрес — из проверенного X-Forwarded-For доверенных
	// балансировщиков (httpx.ClientIP).
	addr, _ := httpx.ClientIPFromContext(ctx)
	in := deviceport.BindDeviceRequest{
		TenantID: tc.TenantID, SerialNumber: req.Body.SerialNumber, ClaimCode: req.Body.ClaimCode,
		RequestedBy: tc.UserID, ClientAddress: addr,
	}
	if req.Body.Room != nil {
		in.Room = *req.Body.Room
	}
	if req.Body.SiteId != nil {
		in.SiteID = *req.Body.SiteId
	}
	resp, err := s.devices.BindDevice(ctx, in)
	if err != nil {
		return nil, err
	}
	location := BaseURL + "/organizations/" + tc.TenantID.String() + "/devices/" + resp.Device.DeviceID.String()
	return api.BindDevice201JSONResponse{
		Body:    device(resp.Device),
		Headers: api.BindDevice201ResponseHeaders{Location: &location},
	}, nil
}

// ListDevices — GET /organizations/{orgId}/devices (x-required-permission
// organization.view). Фильтр siteIds — устройства этих площадок и, при
// includeUnassigned, нераспределённые; без siteIds — все устройства
// организации (площадок до R1.3.5 нет, область действия любой роли
// организации — вся организация).
func (s *Server) ListDevices(ctx context.Context, req api.ListDevicesRequestObject) (api.ListDevicesResponseObject, error) {
	tc, err := s.authorize(ctx, authz.PermView)
	if err != nil {
		return nil, err
	}
	p, err := page(req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	in := deviceport.ListDevicesRequest{
		TenantID: tc.TenantID, Page: deviceport.PageRequest{Cursor: p.Cursor, Limit: p.Limit},
	}
	if req.Params.SiteIds != nil {
		in.SiteFilter.SiteIDs = *req.Params.SiteIds
	}
	if req.Params.IncludeUnassigned != nil {
		in.SiteFilter.IncludeUnassigned = *req.Params.IncludeUnassigned
	}
	resp, err := s.devices.ListDevices(ctx, in)
	if err != nil {
		return nil, err
	}
	out := api.DeviceList{Items: make([]api.Device, 0, len(resp.Devices)), NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, d := range resp.Devices {
		out.Items = append(out.Items, device(d))
	}
	return api.ListDevices200JSONResponse{Body: out}, nil
}

// GetDevice — GET /organizations/{orgId}/devices/{deviceId}
// (x-required-permission device.view): право на устройство вычисляется
// по его принадлежности организации и площадке (authz, источник —
// Device Identity). Чужое и несуществующее устройство — один ответ 404.
func (s *Server) GetDevice(ctx context.Context, req api.GetDeviceRequestObject) (api.GetDeviceResponseObject, error) {
	tc, id, err := s.authorizeDevice(ctx, req.DeviceId, authz.PermView)
	if err != nil {
		return nil, err
	}
	resp, err := s.devices.GetDevice(ctx, deviceport.GetDeviceRequest{DeviceID: id, TenantID: tc.TenantID})
	if err != nil {
		return nil, err
	}
	return api.GetDevice200JSONResponse(device(resp.Device)), nil
}

// UnbindDevice — DELETE /organizations/{orgId}/devices/{deviceId}:
// отвязка с перевыпуском кода привязки (FR-14b; US-306;
// x-required-permission device.manage — Owner и Admin организации, с R1.3
// и Admin площадки устройства). Ответ — устройство после отвязки и новый
// код: прежний, нанесённый на корпус, недействителен. Чужое и
// несуществующее устройство — один ответ 404.
func (s *Server) UnbindDevice(ctx context.Context, req api.UnbindDeviceRequestObject) (api.UnbindDeviceResponseObject, error) {
	tc, id, err := s.authorizeDevice(ctx, req.DeviceId, authz.PermManage)
	if err != nil {
		return nil, err
	}
	resp, err := s.devices.UnbindDevice(ctx, deviceport.UnbindDeviceRequest{DeviceID: id, TenantID: tc.TenantID, RequestedBy: tc.UserID})
	if err != nil {
		return nil, err
	}
	return api.UnbindDevice200JSONResponse{Device: device(resp.Device), ClaimCode: resp.NewClaimCode}, nil
}

// authorizeDevice — контекст организации и право p на устройство пути
// (x-required-permission device.*). Неразбираемый идентификатор — 404,
// как и чужое устройство (FR-51).
func (s *Server) authorizeDevice(ctx context.Context, raw string, p authz.Permission) (tenantctx.Context, uuid.UUID, error) {
	tc, err := tenantctx.Require(ctx)
	if err != nil {
		return tenantctx.Context{}, uuid.Nil, err
	}
	id, err := parseID(raw)
	if err != nil {
		return tenantctx.Context{}, uuid.Nil, err
	}
	if err := authz.Require(ctx, s.authz, authz.Subject{TenantID: tc.TenantID, UserID: tc.UserID}, p, authz.Device(id)); err != nil {
		return tenantctx.Context{}, uuid.Nil, err
	}
	return tc, id, nil
}

// device — устройство в типах контракта.
func device(d deviceport.Device) api.Device {
	interval := int(d.RequestedTelemetryIntervalSec)
	out := api.Device{
		DeviceId:                      d.DeviceID,
		SerialNumber:                  d.SerialNumber,
		Status:                        deviceStatus[d.Status],
		BindingGeneration:             d.BindingGeneration,
		RequestedTelemetryIntervalSec: &interval,
	}
	if d.SiteID != uuid.Nil {
		site := d.SiteID.String()
		out.SiteId = &site
	}
	if d.Room != "" {
		room := d.Room
		out.Room = &room
	}
	if d.ReportedTelemetryIntervalSec > 0 {
		reported := int(d.ReportedTelemetryIntervalSec)
		out.ReportedTelemetryIntervalSec = &reported
	}
	if !d.BoundAt.IsZero() {
		bound := d.BoundAt
		out.BoundAt = &bound
	}
	return out
}

var deviceStatus = map[deviceport.DeviceStatus]api.DeviceLifecycleStatus{
	deviceport.DeviceStatusProvisioned: api.DeviceLifecycleStatusProvisioned,
	deviceport.DeviceStatusBound:       api.DeviceLifecycleStatusBound,
	deviceport.DeviceStatusUnbound:     api.DeviceLifecycleStatusUnbound,
	deviceport.DeviceStatusBlocked:     api.DeviceLifecycleStatusBlocked,
}
