package domain

import (
	"time"

	"github.com/google/uuid"
)

// Metric — метрика; значения — alveola.common.v1.Metric без префикса.
// В показании — доминирующая метрика индекса (aqi_dominant_metric):
// UNKNOWN — ни одна метрика не вышла из комфортного диапазона, и
// доминирующей нет (06-data-contracts.md, раздел 5).
type Metric string

// Метрики.
const (
	MetricUnknown      Metric = "UNKNOWN"
	MetricCO2PPM       Metric = "CO2_PPM"
	MetricTemperatureC Metric = "TEMPERATURE_C"
	MetricHumidityPct  Metric = "HUMIDITY_PCT"
)

// RawPoint — точка сырого показания (сообщение RawPoint). Индекс не
// пересчитывается при чтении: он посчитан при приёме и хранится вместе с
// версией методики (решение Р-4, C4 L4 10i README).
type RawPoint struct {
	ObservedAt        time.Time
	CO2PPM            float64
	TemperatureC      float64
	HumidityPct       float64
	AQI               int32
	AQIDominantMetric Metric
	AQIFormulaVersion int32
}

// LatestReading — последнее показание устройства (сообщение
// LatestReading). Признак устаревания (stale) и число открытых тревог
// (active_alert_count) добавит задача, которая их вычисляет (R0.6.7):
// первому нужен интервал передачи из реестра устройств, второму —
// Monitoring & Rules.
type LatestReading struct {
	DeviceID uuid.UUID
	// SiteID — площадка на момент показания; uuid.Nil — нераспределено.
	SiteID uuid.UUID
	// Room — подпись помещения; пусто — не задана.
	Room  string
	Point RawPoint
}

// MaxLatestDevices — предел числа устройств в ответе текущих показаний.
// В десять раз больше базового предела устройств самых крупных тарифов
// (100 у Pro и Enterprise, 14-pricing-model.md, раздел 2) — запас на
// индивидуальное расширение (FR-45): ответ дашборда полон для любой
// организации, а запрос без предела при ошибке в предикате выгреб бы всю
// таблицу (10i/05, limitRule).
const MaxLatestDevices = 1000
