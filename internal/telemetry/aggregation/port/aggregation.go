package port

import (
	"context"

	"github.com/google/uuid"

	"alveola/internal/telemetry/aggregation/domain"
)

// TelemetryAggregation — входящий порт модуля:
// alveola.aggregation.v1.TelemetryAggregationService (00-conventions.md,
// раздел 2.2). На R0–R1 его реализует internal/telemetry/aggregation/app
// внутри процесса, на R2 — gRPC-клиент того же сервиса.
//
// Объявлены только реализованные методы: история (R0.6.6), выгрузка,
// удаление данных организации и пересчёт агрегатов (R1) добавят задачи,
// которые их реализуют.
type TelemetryAggregation interface {
	// GetLatestReadings — последнее показание каждого устройства
	// организации (FR-25a). Показания других организаций не возвращаются
	// ни при каком перечне устройств: предикат по организации в запросе
	// к ClickHouse обязателен (RLS там нет, 10i README).
	GetLatestReadings(ctx context.Context, req GetLatestReadingsRequest) (GetLatestReadingsResponse, error)
	// UpdateRetention — новый срок хранения существующих показаний
	// организации при смене тарифа (решение Р-7): retention_days
	// переписывается в показаниях и агрегатах, после чего время жизни
	// строк пересчитывается асинхронно. Вызывает планировщик (R0.6.5).
	UpdateRetention(ctx context.Context, req UpdateRetentionRequest) (UpdateRetentionResponse, error)
}

// Перечисления и сообщения контракта объявлены в domain и доступны
// через порт псевдонимами: другие модули импортируют только port.
type (
	Metric        = domain.Metric
	RawPoint      = domain.RawPoint
	LatestReading = domain.LatestReading
)

// Значения перечисления Metric.
const (
	MetricUnknown      = domain.MetricUnknown
	MetricCO2PPM       = domain.MetricCO2PPM
	MetricTemperatureC = domain.MetricTemperatureC
	MetricHumidityPct  = domain.MetricHumidityPct
)

// MaxLatestDevices — предел числа устройств в ответе GetLatestReadings.
const MaxLatestDevices = domain.MaxLatestDevices

// GetLatestReadingsRequest — сообщение GetLatestReadingsRequest. Фильтр
// по площадкам (site_filter) добавит задача, которая его обрабатывает:
// площадок до R1 нет, а область действия роли — R0.4.x.
type GetLatestReadingsRequest struct {
	// TenantID — организация; обязательна. Источник — субъект запроса
	// (00-conventions.md, раздел 9), а не параметр пути.
	TenantID uuid.UUID
	// DeviceIDs — перечень устройств; пусто — все устройства организации.
	// Не больше MaxLatestDevices.
	DeviceIDs []uuid.UUID
}

// GetLatestReadingsResponse — сообщение GetLatestReadingsResponse:
// устройства, по которым есть хотя бы одно показание, по возрастанию
// device_id.
type GetLatestReadingsResponse struct {
	Items []LatestReading
}

// MaxRetentionDays — наибольший допустимый срок хранения (UInt16).
const MaxRetentionDays = domain.MaxRetentionDays

// UpdateRetentionRequest — сообщение UpdateRetentionRequest.
type UpdateRetentionRequest struct {
	TenantID uuid.UUID
	// RetentionDays — новый срок, сутки: от 1 до MaxRetentionDays.
	RetentionDays int32
}

// UpdateRetentionResponse — сообщение UpdateRetentionResponse.
type UpdateRetentionResponse struct {
	// AffectedRows — строки показаний организации со сроком, отличным от
	// нового (до пересчёта).
	AffectedRows int64
	// MaterializationStarted — пересчёт времени жизни запущен и
	// выполняется асинхронно; false — менять было нечего.
	MaterializationStarted bool
}
