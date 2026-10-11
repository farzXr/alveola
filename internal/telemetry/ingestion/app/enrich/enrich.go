// Package enrich — сборка проверенного показания (C4 L4
// 10b/07-enricher.puml): показание устройства + разрешение организации +
// индекс → тело события telemetry.validated.
package enrich

import (
	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
	"alveola/internal/telemetry/ingestion/app/validate"
	"alveola/internal/telemetry/ingestion/domain"
	"alveola/internal/telemetry/ingestion/domain/aqi"
	"alveola/internal/telemetry/ingestion/port"
)

// Enrich собирает тело telemetry.validated.
//
// Правило времени (10b/07, TimeRule): observed_at — время приёма
// (опорное, по нему правила, группировка и срок хранения), measured_at —
// время устройства, только справочно.
func Enrich(r domain.Reading, res validate.Resolution, idx aqi.Result) port.TelemetryValidated {
	v := port.TelemetryValidated{
		TenantID:          res.TenantID,
		DeviceID:          r.DeviceID,
		ObservedAt:        msgbus.At(r.ReceivedAt),
		MeasuredAt:        msgbus.AtPtr(r.MeasuredAt),
		CO2PPM:            r.CO2PPM,
		TemperatureC:      r.TemperatureC,
		HumidityPct:       r.HumidityPct,
		AQI:               idx.AQI,
		AQIDominantMetric: string(idx.Dominant),
		AQIFormulaVersion: idx.FormulaVersion,
		RetentionDays:     res.RetentionDays,
		Buffered:          r.Buffered,
	}
	if res.SiteID != uuid.Nil {
		site := res.SiteID
		v.SiteID = &site
	}
	if res.Room != "" {
		room := res.Room
		v.Room = &room
	}
	return v
}
