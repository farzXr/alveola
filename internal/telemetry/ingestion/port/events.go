package port

import (
	"github.com/google/uuid"

	"alveola/internal/platform/msgbus"
)

// События модуля (00-conventions.md, раздел 11.1): топик и состав полей —
// 06-data-contracts.md, раздел 3.2, JSON-теги — имена полей Avro-схемы.

// Топик и тип события проверенного показания. Ключ партиционирования —
// «организация + устройство» (msgbus.PartitionKey): здесь поток впервые
// становится партиционированным по организации (NFR-SCAL-1).
const (
	TopicTelemetryValidated     = "telemetry.validated.v1"
	EventTypeTelemetryValidated = "alveola.telemetry.v1.TelemetryValidated"
)

// Значения aqi_dominant_metric (Avro-перечисление Metric).
const (
	MetricUnknown      = "UNKNOWN"
	MetricCO2PPM       = "CO2_PPM"
	MetricTemperatureC = "TEMPERATURE_C"
	MetricHumidityPct  = "HUMIDITY_PCT"
)

// TelemetryValidated — тело события telemetry.validated
// (TelemetryValidated.avsc): показание, для которого подтверждена
// принадлежность организации и рассчитан индекс. Потребители (06, раздел
// 3): Monitoring & Rules (оценка правил), приёмник ClickHouse этого же
// модуля (запись показания), Device Runtime (признак работы датчика,
// R0.5.5).
type TelemetryValidated struct {
	TenantID uuid.UUID `json:"tenant_id"`
	DeviceID uuid.UUID `json:"device_id"`
	// SiteID — площадка на момент приёма; nil — устройство нераспределено.
	SiteID *uuid.UUID `json:"site_id"`
	// Room — подпись помещения; nil — не задана.
	Room *string `json:"room"`
	// ObservedAt — опорное время, равно received_at исходного сообщения.
	ObservedAt msgbus.Millis `json:"observed_at"`
	// MeasuredAt — время по часам устройства; nil — не передано.
	MeasuredAt   *msgbus.Millis `json:"measured_at"`
	CO2PPM       float32        `json:"co2_ppm"`
	TemperatureC float32        `json:"temperature_c"`
	HumidityPct  float32        `json:"humidity_pct"`
	// AQI — сводный индекс 0..500 (06, раздел 5).
	AQI               int32  `json:"aqi"`
	AQIDominantMetric string `json:"aqi_dominant_metric"`
	AQIFormulaVersion int32  `json:"aqi_formula_version"`
	// RetentionDays — срок хранения по тарифу на момент приёма (Р-7).
	RetentionDays int32 `json:"retention_days"`
	Buffered      bool  `json:"buffered"`
}
