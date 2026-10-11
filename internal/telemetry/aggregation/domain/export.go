package domain

import (
	"time"

	"github.com/google/uuid"
)

// ExportRow — сырое показание в выгрузке данных организации (FR-46;
// aggregation.proto, ExportHistory): все колонки измерения, без колонок
// служебного назначения (срок хранения строки).
type ExportRow struct {
	DeviceID uuid.UUID
	// SiteID — площадка на момент показания; uuid.Nil — нераспределено.
	SiteID     uuid.UUID
	ObservedAt time.Time
	// MeasuredAt — время измерения по часам устройства; нулевое — не
	// передано.
	MeasuredAt        time.Time
	CO2PPM            float32
	TemperatureC      float32
	HumidityPct       float32
	AQI               uint16
	AQIDominantMetric string
	AQIFormulaVersion uint8
	// Buffered — показание из буфера устройства, досланное после потери
	// связи (R1.2.4).
	Buffered bool
}
