package httpin

import (
	"context"
	"errors"

	"alveola/api"
	"alveola/internal/platform/apperr"
	"alveola/internal/platform/authz"
	aggregationport "alveola/internal/telemetry/aggregation/port"
)

var errBadMaxPoints = errors.New("httpin: maxPoints вне диапазона 1…20000")

// historyResolution — разрешение контракта (raw, hour, day; по умолчанию
// hour) в перечне порта.
var historyResolution = map[api.GetTelemetryHistoryParamsResolution]aggregationport.Resolution{
	api.GetTelemetryHistoryParamsResolutionRaw:  aggregationport.ResolutionRaw,
	api.GetTelemetryHistoryParamsResolutionHour: aggregationport.ResolutionHour,
	api.GetTelemetryHistoryParamsResolutionDay:  aggregationport.ResolutionDay,
}

var resolutionOut = map[aggregationport.Resolution]api.TelemetryHistoryResolution{
	aggregationport.ResolutionRaw:  api.TelemetryHistoryResolutionRaw,
	aggregationport.ResolutionHour: api.TelemetryHistoryResolutionHour,
	aggregationport.ResolutionDay:  api.TelemetryHistoryResolutionDay,
}

// GetTelemetryHistory — GET /organizations/{orgId}/devices/{deviceId}/telemetry/history
// (FR-25, US-902; x-required-permission device.view): история показаний
// устройства за [from, to) с разрешением raw, hour или day.
//
// Доступ — как к карточке устройства: чужое и несуществующее — один и
// тот же 404 (authz.Device, FR-51), а не пустой ряд: пустой ряд для
// недоступного устройства отличался бы от ответа для несуществующего
// (10i/02, notFoundRule). Разрешение не понижается молча: окно шире
// допустимого либо точек больше maxPoints — 400 с допустимым разрешением
// и шириной окна (схема HistoryRangeProblem). Неразбираемый параметр, окно
// с from не раньше to и maxPoints вне 1…20000 — 400 без этих полей
// (генератор minimum/maximum не проверяет).
func (s *Server) GetTelemetryHistory(ctx context.Context, req api.GetTelemetryHistoryRequestObject) (api.GetTelemetryHistoryResponseObject, error) {
	tc, id, err := s.authorizeDevice(ctx, req.DeviceId, authz.PermView)
	if err != nil {
		return nil, err
	}
	p := req.Params
	if !p.From.Before(p.To) {
		return nil, apperr.Explained(apperr.BadRequest, errors.New("httpin: пустое окно истории"),
			"Начало периода должно быть раньше конца.")
	}
	res := aggregationport.ResolutionHour
	if p.Resolution != nil {
		r, ok := historyResolution[*p.Resolution]
		if !ok {
			return nil, apperr.Explained(apperr.BadRequest, errors.New("httpin: неизвестное разрешение"),
				"Разрешение — raw, hour или day.")
		}
		res = r
	}
	maxPoints := aggregationport.DefaultMaxPoints
	if p.MaxPoints != nil {
		if *p.MaxPoints < 1 || *p.MaxPoints > aggregationport.MaxMaxPoints {
			return nil, apperr.Wrap(apperr.BadRequest, errBadMaxPoints)
		}
		maxPoints = *p.MaxPoints
	}
	resp, err := s.telemetry.GetHistory(ctx, aggregationport.GetHistoryRequest{
		TenantID: tc.TenantID, DeviceID: id, Resolution: res,
		Range:     aggregationport.TimeRange{From: p.From, To: p.To},
		MaxPoints: int32(maxPoints), // #nosec G115 -- диапазон проверен выше
	})
	if err != nil {
		return nil, err
	}
	return api.GetTelemetryHistory200JSONResponse(telemetryHistory(resp)), nil
}

// telemetryHistory — история в типах контракта: точка сырых показаний и
// точка агрегата — разные схемы (oneOf), а не одна с необязательными
// полями.
func telemetryHistory(r aggregationport.GetHistoryResponse) api.TelemetryHistory {
	comparable := r.Comparable
	out := api.TelemetryHistory{
		DeviceId:           r.DeviceID.String(),
		Resolution:         resolutionOut[r.Resolution],
		AqiFormulaVersions: make([]int, 0, len(r.AQIFormulaVersions)),
		Comparable:         &comparable,
		Points:             make([]api.TelemetryHistory_Points_Item, 0, len(r.Raw)+len(r.Aggregated)),
	}
	for _, v := range r.AQIFormulaVersions {
		out.AqiFormulaVersions = append(out.AqiFormulaVersions, int(v))
	}
	if !r.AvailableFrom.IsZero() {
		at := r.AvailableFrom.UTC()
		out.AvailableFrom = &at
	}
	for _, p := range r.Raw {
		point := api.RawPoint{
			Timestamp:         p.ObservedAt,
			Co2Ppm:            float32(p.CO2PPM),
			TemperatureC:      float32(p.TemperatureC),
			HumidityPct:       float32(p.HumidityPct),
			Aqi:               int(p.AQI),
			AqiFormulaVersion: int(p.AQIFormulaVersion),
		}
		if m, ok := rawDominantMetric[p.AQIDominantMetric]; ok {
			point.AqiDominantMetric = &m
		}
		var item api.TelemetryHistory_Points_Item
		// Маршалинг структуры без каналов и функций не отказывает.
		_ = item.FromRawPoint(point) //nolint:errcheck // см. комментарий
		out.Points = append(out.Points, item)
	}
	for _, p := range r.Aggregated {
		value := func(v aggregationport.AggregateValue) *api.AggregateValue {
			return &api.AggregateValue{Avg: float32(v.Avg), Max: float32(v.Max)}
		}
		point := api.AggregatePoint{
			Timestamp:         p.BucketStart,
			Co2Ppm:            value(p.CO2PPM),
			TemperatureC:      value(p.TemperatureC),
			HumidityPct:       value(p.HumidityPct),
			Aqi:               value(p.AQI),
			Samples:           int(p.Samples),
			AqiFormulaVersion: int(p.AQIFormulaVersion),
		}
		var item api.TelemetryHistory_Points_Item
		_ = item.FromAggregatePoint(point) //nolint:errcheck // см. выше
		out.Points = append(out.Points, item)
	}
	return out
}

var rawDominantMetric = map[aggregationport.Metric]api.RawPointAqiDominantMetric{
	aggregationport.MetricCO2PPM:       api.RawPointAqiDominantMetricCo2Ppm,
	aggregationport.MetricTemperatureC: api.RawPointAqiDominantMetricTemperatureC,
	aggregationport.MetricHumidityPct:  api.RawPointAqiDominantMetricHumidityPct,
}
