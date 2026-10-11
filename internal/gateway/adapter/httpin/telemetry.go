package httpin

import (
	"context"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"alveola/api"
	"alveola/internal/gateway/app/tenantctx"
	"alveola/internal/platform/authz"
	aggregationport "alveola/internal/telemetry/aggregation/port"
)

// GetLatestReadings — GET /organizations/{orgId}/telemetry/latest
// (FR-25a): последнее показание каждого устройства организации.
//
// Объём R0.3.7 (сквозной скелет): фильтр deviceIds. Параметры siteIds и
// includeUnassigned принимаются, но не применяются — площадок до R1 нет,
// все устройства нераспределены; область действия роли (Scope Resolver,
// 10a/06) — с площадками. Право organization.view
// (x-required-permission) проверяется по роли участника из
// tenants.users на каждый запрос (authz.Require, R0.4.3); организацию
// пути сверяет с субъектом и её состояние проверяет tenantctx.Binder до
// обработчика (R0.4.2).
// Признак устаревания, категория индекса, число открытых тревог и
// состояние подключения — R0.6.7: до неё connectivity — unknown
// («состояние не определено», схема DeviceStatus), необязательные поля не
// передаются.
func (s *Server) GetLatestReadings(ctx context.Context, req api.GetLatestReadingsRequestObject) (api.GetLatestReadingsResponseObject, error) {
	tc, err := tenantctx.Require(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.Require(ctx, s.authz, authz.Subject{TenantID: tc.TenantID, UserID: tc.UserID},
		authz.PermView, authz.Organization(tc.TenantID)); err != nil {
		return nil, err
	}
	var devices []openapi_types.UUID
	if req.Params.DeviceIds != nil {
		devices = *req.Params.DeviceIds
	}
	resp, err := s.telemetry.GetLatestReadings(ctx, aggregationport.GetLatestReadingsRequest{
		TenantID: tc.TenantID, DeviceIDs: devices,
	})
	if err != nil {
		return nil, err
	}
	out := api.LatestReadingList{Items: make([]api.LatestReading, 0, len(resp.Items))}
	for _, it := range resp.Items {
		out.Items = append(out.Items, latestReading(it))
	}
	return api.GetLatestReadings200JSONResponse(out), nil
}

// latestReading — показание в типах контракта.
func latestReading(it aggregationport.LatestReading) api.LatestReading {
	p := it.Point
	co2, temp, hum := float32(p.CO2PPM), float32(p.TemperatureC), float32(p.HumidityPct)
	version := int(p.AQIFormulaVersion)
	lr := api.LatestReading{
		DeviceId:          it.DeviceID,
		ObservedAt:        p.ObservedAt,
		Co2Ppm:            &co2,
		TemperatureC:      &temp,
		HumidityPct:       &hum,
		Aqi:               int(p.AQI),
		AqiFormulaVersion: &version,
		Connectivity: api.DeviceStatus{
			DeviceId: it.DeviceID,
			Status:   api.DeviceStatusStatusUnknown,
		},
	}
	if site := it.SiteID; site != uuid.Nil {
		lr.SiteId = &site
		lr.Connectivity.SiteId = &site
	}
	if it.Room != "" {
		room := it.Room
		lr.Room = &room
	}
	// UNKNOWN в контракте не передаётся: перечень aqiDominantMetric —
	// только метрики, «доминирующей нет» — отсутствие поля.
	if m, ok := dominantMetric[p.AQIDominantMetric]; ok {
		lr.AqiDominantMetric = &m
	}
	return lr
}

var dominantMetric = map[aggregationport.Metric]api.LatestReadingAqiDominantMetric{
	aggregationport.MetricCO2PPM:       api.LatestReadingAqiDominantMetricCo2Ppm,
	aggregationport.MetricTemperatureC: api.LatestReadingAqiDominantMetricTemperatureC,
	aggregationport.MetricHumidityPct:  api.LatestReadingAqiDominantMetricHumidityPct,
}
