package httpin

import (
	"context"
	"time"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"alveola/api"
	deviceport "alveola/internal/device/identity/port"
	runtimeport "alveola/internal/device/runtime/port"
	"alveola/internal/platform/authz"
)

// GetDeviceStatus — GET /organizations/{orgId}/devices/{deviceId}/status
// (FR-16; x-required-permission device.view): состояние связи устройства
// по признаку живости — online, offline либо unknown («нет сведений»: ни
// одного признака после привязки или после утраты индекса). Чужое и
// несуществующее устройство — 404, как в карточке.
func (s *Server) GetDeviceStatus(ctx context.Context, req api.GetDeviceStatusRequestObject) (api.GetDeviceStatusResponseObject, error) {
	tc, id, err := s.authorizeDevice(ctx, req.DeviceId, authz.PermView)
	if err != nil {
		return nil, err
	}
	resp, err := s.runtime.GetDeviceStatus(ctx, runtimeport.GetDeviceStatusRequest{TenantID: tc.TenantID, DeviceID: id})
	if err != nil {
		return nil, err
	}
	return api.GetDeviceStatus200JSONResponse(deviceStatusOf(resp.Connectivity)), nil
}

// statusBatch — устройств в одном вызове Device Runtime.
const statusBatch = 1000

// GetDevicesStatus — GET /organizations/{orgId}/devices/status
// (x-required-permission organization.view): состояние связи устройств
// организации одним запросом (дашборд, US-901). Перечень устройств — из
// реестра (фильтр siteIds — как у listDevices), deviceIds сужает его:
// идентификатор не из организации в ответ не попадает, а не отвечается
// «неизвестно» — ответ не говорит ничего об устройствах вне области
// действия. Состояние — одним пакетным вызовом Device Runtime на тысячу
// устройств (10h/09, batchRule). Роли площадки — только устройства её
// площадок, без нераспределённых (R1.3.8, FR-10a).
func (s *Server) GetDevicesStatus(ctx context.Context, req api.GetDevicesStatusRequestObject) (api.GetDevicesStatusResponseObject, error) {
	tc, sc, err := s.scoped(ctx)
	if err != nil {
		return nil, err
	}
	var only map[uuid.UUID]bool
	if req.Params.DeviceIds != nil {
		only = make(map[uuid.UUID]bool, len(*req.Params.DeviceIds))
		for _, id := range *req.Params.DeviceIds {
			only[id] = true
		}
	}
	list := deviceport.ListDevicesRequest{TenantID: tc.TenantID, Page: deviceport.PageRequest{Limit: 200}}
	var requested []uuid.UUID
	if req.Params.SiteIds != nil {
		requested = *req.Params.SiteIds
	}
	var ok bool
	if list.SiteFilter.SiteIDs, list.SiteFilter.IncludeUnassigned, ok = siteFilter(sc, requested, false); !ok {
		return api.GetDevicesStatus200JSONResponse(api.DeviceStatusList{Items: []api.DeviceStatus{}}), nil
	}
	var ids []uuid.UUID
	for {
		page, err := s.devices.ListDevices(ctx, list)
		if err != nil {
			return nil, err
		}
		for _, d := range page.Devices {
			if only == nil || only[d.DeviceID] {
				ids = append(ids, d.DeviceID)
			}
		}
		// Курсор, не продвинувший перечень, — конец: обход не зацикливается
		// на дефекте источника.
		if page.Page.NextCursor == "" || page.Page.NextCursor == list.Page.Cursor {
			break
		}
		list.Page.Cursor = page.Page.NextCursor
	}
	out := api.DeviceStatusList{Items: make([]api.DeviceStatus, 0, len(ids))}
	for start := 0; start < len(ids); start += statusBatch {
		resp, err := s.runtime.BatchGetDeviceStatus(ctx, runtimeport.BatchGetDeviceStatusRequest{
			TenantID: tc.TenantID, DeviceIDs: ids[start:min(start+statusBatch, len(ids))],
		})
		if err != nil {
			return nil, err
		}
		for _, c := range resp.Items {
			out.Items = append(out.Items, deviceStatusOf(c))
		}
	}
	return api.GetDevicesStatus200JSONResponse(out), nil
}

// deviceStatusOf — состояние связи в типах контракта (схема DeviceStatus).
func deviceStatusOf(c runtimeport.DeviceConnectivity) api.DeviceStatus {
	out := api.DeviceStatus{DeviceId: c.DeviceID, Status: connectivityState[c.State]}
	if out.Status == "" {
		out.Status = api.DeviceStatusStatusUnknown
	}
	if r, ok := statusReason[c.Reason]; ok {
		out.Reason = &r
	}
	if !c.LastSeenAt.IsZero() {
		seen := c.LastSeenAt.UTC().Truncate(time.Millisecond)
		out.LastSeenAt = &seen
	}
	if c.SiteID != uuid.Nil {
		site := openapi_types.UUID(c.SiteID)
		out.SiteId = &site
	}
	return out
}

var connectivityState = map[runtimeport.ConnectivityState]api.DeviceStatusStatus{
	runtimeport.StateOnline:  api.DeviceStatusStatusOnline,
	runtimeport.StateOffline: api.DeviceStatusStatusOffline,
	runtimeport.StateUnknown: api.DeviceStatusStatusUnknown,
}

var statusReason = map[runtimeport.StatusReason]api.DeviceStatusReason{
	runtimeport.ReasonHeartbeatTimeout:            api.DeviceStatusReasonHeartbeatTimeout,
	runtimeport.ReasonReconnect:                   api.DeviceStatusReasonReconnect,
	runtimeport.ReasonDeviceUnbound:               api.DeviceStatusReasonDeviceUnbound,
	runtimeport.ReasonUnknown:                     api.DeviceStatusReasonUnknown,
	runtimeport.ReasonCleanDisconnect:             api.DeviceStatusReasonCleanDisconnect,
	runtimeport.ReasonNotReturnedAfterMaintenance: api.DeviceStatusReasonNotReturnedAfterMaintenance,
}
