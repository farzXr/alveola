// Package latest — текущие показания устройств организации (FR-25a,
// US-905; C4 L4 10i: путь «gRPC API → Scope Filter → Query Builder →
// ClickHouse Reader»): метод GetLatestReadings порта
// port.TelemetryAggregation (порт целиком собирает app.Service).
package latest

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	deviceport "alveola/internal/device/identity/port"
	monitoringport "alveola/internal/monitoring/port"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/clock"
	"alveola/internal/telemetry/aggregation/domain"
	"alveola/internal/telemetry/aggregation/port"
)

// Reader — чтение последних показаний из хранилища (10i/05, 10i/06).
// Предикат по организации — обязанность реализации, и он присутствует
// всегда, даже при заданном перечне устройств.
type Reader interface {
	Latest(ctx context.Context, tenantID uuid.UUID, deviceIDs []uuid.UUID, limit int) ([]domain.LatestReading, error)
}

// Devices — используемая часть порта Device Identity: в монолите —
// прикладной сервис, в выделенном сервисе — gRPC-клиент (R2.5.3).
type Devices interface {
	ListDevices(ctx context.Context, req deviceport.ListDevicesRequest) (deviceport.ListDevicesResponse, error)
}

// Alerts — используемая часть порта Monitoring & Rules.
type Alerts interface {
	ListAlerts(ctx context.Context, req monitoringport.ListAlertsRequest) (monitoringport.ListAlertsResponse, error)
}

// Service — текущие показания.
type Service struct {
	reader  Reader
	devices Devices
	alerts  Alerts
	clock   clock.Clock
}

// New собирает сервис. devices — реестр устройств: перечень устройств
// организации в пределах фильтра площадок (10i/02, Scope Filter:
// DeviceLookup) и интервал передачи для признака устаревания; alerts —
// Monitoring & Rules: число открытых тревог устройства.
func New(reader Reader, devices Devices, alerts Alerts, clk clock.Clock) *Service {
	if clk == nil {
		clk = clock.System{}
	}
	return &Service{reader: reader, devices: devices, alerts: alerts, clock: clk}
}

// devicePage — устройств на страницу перечня реестра (наибольшая
// страница PageRequest).
const devicePage = 200

// GetLatestReadings возвращает последнее показание каждого устройства
// организации req.TenantID в пределах фильтра площадок (и перечня
// req.DeviceIDs) с признаком устаревания и числом открытых тревог.
//
// Перечень устройств — из реестра, а не из ClickHouse: устройство,
// отвязанное от организации, остаётся в таблице показаний с её
// tenant_id до истечения срока хранения, но к текущим показаниям
// организации больше не относится. Фильтрация — до обращения к
// ClickHouse: модель прав и площадок живёт в PostgreSQL (10i/02,
// applyAlgorithm), в запрос уходит перечень идентификаторов.
func (s *Service) GetLatestReadings(ctx context.Context, req port.GetLatestReadingsRequest) (port.GetLatestReadingsResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.GetLatestReadingsResponse{}, apperr.New(apperr.Invalid, "aggregation: не задана организация")
	}
	requested := slices.Clone(req.DeviceIDs)
	slices.SortFunc(requested, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	requested = slices.Compact(requested)
	if len(requested) > domain.MaxLatestDevices {
		return port.GetLatestReadingsResponse{}, apperr.InvalidInput(
			apperr.Violation{Pointer: "/query/deviceIds", Detail: fmt.Sprintf("не больше %d устройств", domain.MaxLatestDevices), Code: "too_many"})
	}

	intervals, err := s.scope(ctx, req, requested)
	if err != nil {
		return port.GetLatestReadingsResponse{}, err
	}
	if len(intervals) == 0 {
		return port.GetLatestReadingsResponse{}, nil
	}
	ids := make([]uuid.UUID, 0, len(intervals))
	for id := range intervals {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	if len(ids) > domain.MaxLatestDevices {
		ids = ids[:domain.MaxLatestDevices]
	}
	items, err := s.reader.Latest(ctx, req.TenantID, ids, domain.MaxLatestDevices)
	if err != nil {
		return port.GetLatestReadingsResponse{}, err
	}
	active, err := s.activeAlerts(ctx, req.TenantID)
	if err != nil {
		return port.GetLatestReadingsResponse{}, err
	}
	now := s.clock.Now()
	for i := range items {
		it := &items[i]
		it.Stale = domain.IsStale(it.Point.ObservedAt, now, intervals[it.DeviceID])
		it.ActiveAlertCount = active[it.DeviceID]
	}
	return port.GetLatestReadingsResponse{Items: items}, nil
}

// scope — устройства организации в пределах фильтра площадок и перечня
// requested (пусто — без перечня) с интервалом передачи каждого.
// Идентификатор не из организации в перечень не попадает: ответ ничего
// не говорит об устройствах вне области действия (10i/02).
func (s *Service) scope(ctx context.Context, req port.GetLatestReadingsRequest, requested []uuid.UUID) (map[uuid.UUID]time.Duration, error) {
	only := make(map[uuid.UUID]bool, len(requested))
	for _, id := range requested {
		only[id] = true
	}
	list := deviceport.ListDevicesRequest{
		TenantID:   req.TenantID,
		SiteFilter: deviceport.SiteFilter{SiteIDs: req.SiteFilter.SiteIDs, IncludeUnassigned: req.SiteFilter.IncludeUnassigned},
		Page:       deviceport.PageRequest{Limit: devicePage},
	}
	out := map[uuid.UUID]time.Duration{}
	for {
		page, err := s.devices.ListDevices(ctx, list)
		if err != nil {
			return nil, fmt.Errorf("aggregation: устройства организации: %w", err)
		}
		for _, d := range page.Devices {
			if len(only) > 0 && !only[d.DeviceID] {
				continue
			}
			out[d.DeviceID] = interval(d)
		}
		// Курсор, не продвинувший перечень, — конец: обход не зацикливается
		// на дефекте источника.
		if page.Page.NextCursor == "" || page.Page.NextCursor == list.Page.Cursor {
			return out, nil
		}
		list.Page.Cursor = page.Page.NextCursor
	}
}

// interval — интервал передачи устройства: подтверждённый устройством,
// если он есть (FR-19: устройство подтверждает применённый интервал),
// иначе запрошенный.
func interval(d deviceport.Device) time.Duration {
	sec := d.ReportedTelemetryIntervalSec
	if sec <= 0 {
		sec = d.RequestedTelemetryIntervalSec
	}
	return time.Duration(sec) * time.Second
}

// activeAlerts — число открытых тревог (FIRING и ACKNOWLEDGED) по
// устройствам организации: страницы ListAlerts. Открытых тревог на
// организацию — единицы: одна на правило и устройство (ключ подавления,
// 06-data-contracts.md, раздел 4.1.1).
func (s *Service) activeAlerts(ctx context.Context, tenantID uuid.UUID) (map[uuid.UUID]int32, error) {
	req := monitoringport.ListAlertsRequest{
		TenantID: tenantID,
		States:   []monitoringport.AlertState{monitoringport.AlertStateFiring, monitoringport.AlertStateAcknowledged},
		Page:     monitoringport.PageRequest{Limit: monitoringport.MaxPageLimit},
	}
	out := map[uuid.UUID]int32{}
	for {
		page, err := s.alerts.ListAlerts(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("aggregation: открытые тревоги: %w", err)
		}
		for _, a := range page.Alerts {
			out[a.DeviceID]++
		}
		if page.Page.NextCursor == "" || page.Page.NextCursor == req.Page.Cursor {
			return out, nil
		}
		req.Page.Cursor = page.Page.NextCursor
	}
}
