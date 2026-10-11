package httpin

import (
	"context"

	"github.com/google/uuid"

	"alveola/api"
	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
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
// области действия (R1.3.8, US-904): роли организации — вся организация,
// роли площадки — её площадки без нераспределённых (FR-10a). Состояние
// подключения (connectivity) — одним пакетным вызовом Device Runtime на
// страницу (сверка R0.10.6, G4-17, G5-34).
func (s *Server) ListDevices(ctx context.Context, req api.ListDevicesRequestObject) (api.ListDevicesResponseObject, error) {
	tc, sc, err := s.scoped(ctx)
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
	var requested []uuid.UUID
	if req.Params.SiteIds != nil {
		requested = *req.Params.SiteIds
	}
	var ok bool
	in.SiteFilter.SiteIDs, in.SiteFilter.IncludeUnassigned, ok = siteFilter(sc, requested,
		req.Params.IncludeUnassigned != nil && *req.Params.IncludeUnassigned)
	if !ok {
		return api.ListDevices200JSONResponse{Body: api.DeviceList{Items: []api.Device{}}}, nil
	}
	resp, err := s.devices.ListDevices(ctx, in)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(resp.Devices))
	for _, d := range resp.Devices {
		ids = append(ids, d.DeviceID)
	}
	conn, err := s.connectivity(ctx, tc.TenantID, ids)
	if err != nil {
		return nil, err
	}
	out := api.DeviceList{Items: make([]api.Device, 0, len(resp.Devices)), NextCursor: nextCursor(resp.Page.NextCursor)}
	for _, d := range resp.Devices {
		out.Items = append(out.Items, withConnectivity(device(d), conn))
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
	conn, err := s.connectivity(ctx, tc.TenantID, []uuid.UUID{id})
	if err != nil {
		return nil, err
	}
	return api.GetDevice200JSONResponse(withConnectivity(device(resp.Device), conn)), nil
}

// connectivity — состояние подключения устройств ids одним пакетным
// вызовом Device Runtime (страница перечня — не больше 200 устройств,
// statusBatch — 1000; 10h/09, batchRule).
func (s *Server) connectivity(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]runtimeport.DeviceConnectivity, error) {
	out := make(map[uuid.UUID]runtimeport.DeviceConnectivity, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	resp, err := s.runtime.BatchGetDeviceStatus(ctx, runtimeport.BatchGetDeviceStatusRequest{TenantID: tenantID, DeviceIDs: ids})
	if err != nil {
		return nil, err
	}
	for _, c := range resp.Items {
		out[c.DeviceID] = c
	}
	return out, nil
}

// withConnectivity — устройство с состоянием подключения; о котором
// Device Runtime ничего не вернул — unknown.
func withConnectivity(d api.Device, conn map[uuid.UUID]runtimeport.DeviceConnectivity) api.Device {
	c, ok := conn[d.DeviceId]
	if !ok {
		c = runtimeport.DeviceConnectivity{DeviceID: d.DeviceId, State: runtimeport.StateUnknown}
	}
	status := deviceStatusOf(c)
	d.Connectivity = &status
	return d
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
