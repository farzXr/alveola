// Package status — чтение состояния связи (C4 L4 10h/09-status-query-api.puml,
// Status Query API): реализация входящего порта port.DeviceRuntime.
package status

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"alveola/internal/device/runtime/app/liveness"
	"alveola/internal/device/runtime/domain"
	"alveola/internal/device/runtime/port"
	"alveola/internal/platform/apperr"
)

// maxBatch — устройств в одном пакетном запросе.
const maxBatch = 1000

// Service — состояние связи устройств.
type Service struct {
	store liveness.Store
}

// New возвращает сервис.
func New(store liveness.Store) *Service { return &Service{store: store} }

// Service — часть port.DeviceRuntime: состояние связи (команды — app/commands, вместе — app.Service).

// GetDeviceStatus — port.DeviceRuntime.
func (s *Service) GetDeviceStatus(ctx context.Context, req port.GetDeviceStatusRequest) (port.GetDeviceStatusResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetDeviceStatusResponse{}, errNoTenant
	}
	c, err := s.connectivity(ctx, req.TenantID, req.DeviceID)
	if err != nil {
		return port.GetDeviceStatusResponse{}, err
	}
	return port.GetDeviceStatusResponse{Connectivity: c}, nil
}

// BatchGetDeviceStatus — port.DeviceRuntime.
func (s *Service) BatchGetDeviceStatus(ctx context.Context, req port.BatchGetDeviceStatusRequest) (port.BatchGetDeviceStatusResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.BatchGetDeviceStatusResponse{}, errNoTenant
	}
	if len(req.DeviceIDs) > maxBatch {
		return port.BatchGetDeviceStatusResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/device_ids", Detail: fmt.Sprintf("не больше %d устройств", maxBatch), Code: "too-many",
		})
	}
	out := port.BatchGetDeviceStatusResponse{Items: make([]port.DeviceConnectivity, 0, len(req.DeviceIDs))}
	for _, id := range req.DeviceIDs {
		c, err := s.connectivity(ctx, req.TenantID, id)
		if err != nil {
			return port.BatchGetDeviceStatusResponse{}, err
		}
		out.Items = append(out.Items, c)
	}
	return out, nil
}

var errNoTenant = apperr.InvalidInput(apperr.Violation{
	Pointer: "/tenant_id", Detail: "идентификатор организации не задан", Code: "required",
})

// connectivity — состояние устройства id организации tenantID. Запись
// другой организации и отсутствие записи — UNKNOWN, а не OFFLINE
// (10h/09: tenantFilterRule, missingRule): «нет данных» не утверждает
// больше, чем известно, и не раскрывает чужого состояния.
func (s *Service) connectivity(ctx context.Context, tenantID, id uuid.UUID) (port.DeviceConnectivity, error) {
	c := port.DeviceConnectivity{
		DeviceID: id, TenantID: tenantID, State: port.StateUnknown, Reason: port.ReasonUnknown,
		TimeoutSec: int32(domain.HeartbeatTimeout.Seconds()),
	}
	l, found, err := s.store.Get(ctx, id)
	if err != nil {
		return port.DeviceConnectivity{}, apperr.Wrap(apperr.Unavailable, fmt.Errorf("runtime: состояние связи: %w", err))
	}
	if !found || l.Ref.TenantID != tenantID {
		return c, nil
	}
	c.SiteID = l.Ref.SiteID
	c.State, c.Reason = l.Status, l.Reason
	c.LastSeenAt, c.ChangedAt = l.LastSeenAt, l.ChangedAt
	return c, nil
}
