package httpin

import (
	"context"

	"github.com/google/uuid"

	"alveola/api"
	runtimeport "alveola/internal/device/runtime/port"
	aggregationport "alveola/internal/telemetry/aggregation/port"
)

// GetLatestReadings — GET /organizations/{orgId}/telemetry/latest
// (FR-25a, US-905; x-required-permission organization.view): последнее
// показание каждого устройства организации одним запросом — значения,
// индекс и его категория, признак устаревания, число открытых тревог и
// состояние подключения.
//
// Признак устаревания и число тревог считает Telemetry Aggregation
// (поля LatestReading aggregation.proto); категория индекса и состояние
// подключения — поля REST-представления, их собирает Gateway: категорию —
// по шкале 06-data-contracts.md, раздел 5.3, состояние — одним пакетным
// вызовом Device Runtime (BatchGetDeviceStatus; unknown — «нет
// сведений»).
//
// Фильтр площадок (siteIds, includeUnassigned) передаётся порту как
// SiteFilter и применяется реестром устройств — в пределах области
// действия (R1.3.8, US-904): роли площадки — её площадки, без
// нераспределённых и с includeUnassigned=true (FR-10a); deviceIds чужой
// площадки в ответ не попадают — перечень устройств строится из реестра
// по этому отбору.
func (s *Server) GetLatestReadings(ctx context.Context, req api.GetLatestReadingsRequestObject) (api.GetLatestReadingsResponseObject, error) {
	tc, sc, err := s.scoped(ctx)
	if err != nil {
		return nil, err
	}
	in := aggregationport.GetLatestReadingsRequest{TenantID: tc.TenantID}
	if req.Params.DeviceIds != nil {
		in.DeviceIDs = *req.Params.DeviceIds
	}
	var requested []uuid.UUID
	if req.Params.SiteIds != nil {
		requested = *req.Params.SiteIds
	}
	var ok bool
	in.SiteFilter.SiteIDs, in.SiteFilter.IncludeUnassigned, ok = siteFilter(sc, requested,
		req.Params.IncludeUnassigned != nil && *req.Params.IncludeUnassigned)
	if !ok {
		return api.GetLatestReadings200JSONResponse(api.LatestReadingList{Items: []api.LatestReading{}}), nil
	}
	resp, err := s.telemetry.GetLatestReadings(ctx, in)
	if err != nil {
		return nil, err
	}
	connectivity := map[uuid.UUID]runtimeport.DeviceConnectivity{}
	if len(resp.Items) > 0 {
		ids := make([]uuid.UUID, 0, len(resp.Items))
		for _, it := range resp.Items {
			ids = append(ids, it.DeviceID)
		}
		// Не больше MaxLatestDevices (1000) устройств — один вызов
		// (statusBatch, 10h/09 batchRule).
		status, err := s.runtime.BatchGetDeviceStatus(ctx, runtimeport.BatchGetDeviceStatusRequest{
			TenantID: tc.TenantID, DeviceIDs: ids,
		})
		if err != nil {
			return nil, err
		}
		for _, c := range status.Items {
			connectivity[c.DeviceID] = c
		}
	}
	out := api.LatestReadingList{Items: make([]api.LatestReading, 0, len(resp.Items))}
	for _, it := range resp.Items {
		out.Items = append(out.Items, latestReading(it, connectivity[it.DeviceID]))
	}
	return api.GetLatestReadings200JSONResponse(out), nil
}

// latestReading — показание в типах контракта. Состояние подключения
// устройства, о котором Device Runtime ничего не вернул, — unknown.
func latestReading(it aggregationport.LatestReading, c runtimeport.DeviceConnectivity) api.LatestReading {
	p := it.Point
	co2, temp, hum := float32(p.CO2PPM), float32(p.TemperatureC), float32(p.HumidityPct)
	version := int(p.AQIFormulaVersion)
	stale := it.Stale
	alerts := int(it.ActiveAlertCount)
	category := aqiCategory(p.AQI)
	if c.DeviceID == uuid.Nil {
		c = runtimeport.DeviceConnectivity{DeviceID: it.DeviceID, State: runtimeport.StateUnknown}
	}
	lr := api.LatestReading{
		DeviceId:          it.DeviceID,
		ObservedAt:        p.ObservedAt,
		Co2Ppm:            &co2,
		TemperatureC:      &temp,
		HumidityPct:       &hum,
		Aqi:               int(p.AQI),
		AqiCategory:       &category,
		AqiFormulaVersion: &version,
		Stale:             &stale,
		ActiveAlertCount:  &alerts,
		Connectivity:      deviceStatusOf(c),
	}
	if site := it.SiteID; site != uuid.Nil {
		lr.SiteId = &site
		if lr.Connectivity.SiteId == nil {
			lr.Connectivity.SiteId = &site
		}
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

// aqiCategory — категория индекса по шкале 06-data-contracts.md, раздел
// 5.3 (столбец «Категория» таблицы CO₂): нижняя граница диапазона входит
// в него, верхняя — в следующий, как у классификации веб-клиента
// (@alveola/domain, classifyAqi, R0.9.1).
func aqiCategory(aqi int32) api.LatestReadingAqiCategory {
	switch {
	case aqi < 50:
		return api.LatestReadingAqiCategoryGood
	case aqi < 100:
		return api.LatestReadingAqiCategoryAcceptable
	case aqi < 150:
		return api.LatestReadingAqiCategoryUnhealthyForSensitive
	case aqi < 200:
		return api.LatestReadingAqiCategoryUnhealthy
	case aqi < 300:
		return api.LatestReadingAqiCategoryVeryUnhealthy
	default:
		return api.LatestReadingAqiCategoryHazardous
	}
}

var dominantMetric = map[aggregationport.Metric]api.LatestReadingAqiDominantMetric{
	aggregationport.MetricCO2PPM:       api.LatestReadingAqiDominantMetricCo2Ppm,
	aggregationport.MetricTemperatureC: api.LatestReadingAqiDominantMetricTemperatureC,
	aggregationport.MetricHumidityPct:  api.LatestReadingAqiDominantMetricHumidityPct,
}
