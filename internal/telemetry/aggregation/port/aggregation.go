package port

import (
	"context"
	"io"
	"time"

	"github.com/google/uuid"

	"alveola/internal/telemetry/aggregation/domain"
)

// TelemetryAggregation — входящий порт модуля:
// alveola.aggregation.v1.TelemetryAggregationService (00-conventions.md,
// раздел 2.2). На R0–R1 его реализует internal/telemetry/aggregation/app
// внутри процесса, на R2 — gRPC-клиент того же сервиса.
//
// Объявлены только реализованные методы: пересчёт агрегатов (R1)
// добавит задача, которая его реализует.
type TelemetryAggregation interface {
	// GetLatestReadings — последнее показание каждого устройства
	// организации (FR-25a). Показания других организаций не возвращаются
	// ни при каком перечне устройств: предикат по организации в запросе
	// к ClickHouse обязателен (RLS там нет, 10i README).
	GetLatestReadings(ctx context.Context, req GetLatestReadingsRequest) (GetLatestReadingsResponse, error)
	// GetHistory — история показаний устройства за период с выбранным
	// разрешением (FR-25; R0.6.6). Разрешение не понижается молча: окно
	// шире допустимого либо точек больше MaxPoints — ошибка вида
	// apperr.BadRequest с допустимым разрешением и шириной окна
	// (apperr.WindowOf). Начало окна старше срока хранения тарифа —
	// AvailableFrom. Принадлежность устройства организации проверяет
	// вызывающий (Gateway, право device.view); запрос к ClickHouse всё
	// равно несёт предикат по организации.
	GetHistory(ctx context.Context, req GetHistoryRequest) (GetHistoryResponse, error)
	// UpdateRetention — новый срок хранения существующих показаний
	// организации при смене тарифа (решение Р-7): retention_days
	// переписывается в показаниях и агрегатах, после чего время жизни
	// строк пересчитывается асинхронно. Вызывает планировщик (R0.6.5).
	UpdateRetention(ctx context.Context, req UpdateRetentionRequest) (UpdateRetentionResponse, error)
	// ExportHistory — история показаний организации в машиночитаемом виде
	// для выгрузки данных организации (FR-46; R1.5.2): CSV с заголовком в
	// w, по строке на показание, по устройствам и времени. Разрешение — только
	// сырые показания (агрегаты выводимы из них); пустой Range — весь срок
	// хранения; пустой DeviceIDs — все устройства организации. Вызывает
	// планировщик: архив пишет он, форматирование — здесь (10k/07, правка
	// 4). Отличие от .proto: поток ответов с адресом архива заменён записью
	// в w — на R2 gRPC-клиент порта перекладывает поток в тот же w.
	ExportHistory(ctx context.Context, req ExportHistoryRequest, w io.Writer) (ExportHistoryResponse, error)
	// PurgeTenantData — удаление показаний и агрегатов организации (FR-47;
	// R1.5.3; 06-data-contracts.md, раздел 4.4: DELETE … WHERE tenant_id по
	// всем трём таблицам). Идемпотентно: повтор после удаления —
	// AlreadyPurged. Вызывает планировщик (шаг саги).
	PurgeTenantData(ctx context.Context, req PurgeTenantDataRequest) (PurgeTenantDataResponse, error)
}

// Перечисления и сообщения контракта объявлены в domain и доступны
// через порт псевдонимами: другие модули импортируют только port.
type (
	Metric         = domain.Metric
	RawPoint       = domain.RawPoint
	LatestReading  = domain.LatestReading
	Resolution     = domain.Resolution
	AggregatePoint = domain.AggregatePoint
	AggregateValue = domain.AggregateValue
)

// Значения перечисления Resolution.
const (
	ResolutionRaw  = domain.ResolutionRaw
	ResolutionHour = domain.ResolutionHour
	ResolutionDay  = domain.ResolutionDay
)

// Пределы запроса истории.
const (
	MaxRawWindow     = domain.MaxRawWindow
	MaxHourWindow    = domain.MaxHourWindow
	DefaultMaxPoints = domain.DefaultMaxPoints
	MaxMaxPoints     = domain.MaxMaxPoints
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

// GetLatestReadingsRequest — сообщение GetLatestReadingsRequest.
type GetLatestReadingsRequest struct {
	// TenantID — организация; обязательна. Источник — субъект запроса
	// (00-conventions.md, раздел 9), а не параметр пути.
	TenantID uuid.UUID
	// DeviceIDs — перечень устройств; пусто — все устройства организации.
	// Не больше MaxLatestDevices.
	DeviceIDs []uuid.UUID
	// SiteFilter — фильтр площадок (alveola.common.v1.SiteFilter): пустой
	// перечень — все устройства; иначе — устройства этих площадок и, если
	// IncludeUnassigned, нераспределённые.
	SiteFilter SiteFilter
}

// SiteFilter — alveola.common.v1.SiteFilter.
type SiteFilter struct {
	SiteIDs           []uuid.UUID
	IncludeUnassigned bool
}

// StaleIntervals — порог устаревания показания в интервалах передачи.
const StaleIntervals = domain.StaleIntervals

// GetLatestReadingsResponse — сообщение GetLatestReadingsResponse:
// устройства организации (по реестру, в пределах фильтра), по которым
// есть хотя бы одно показание, по возрастанию device_id.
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

// ExportHistoryRequest — сообщение ExportHistoryRequest.
type ExportHistoryRequest struct {
	TenantID uuid.UUID
	// DeviceIDs — пусто — все устройства организации.
	DeviceIDs []uuid.UUID
	// Range — пустой — весь срок хранения.
	Range TimeRange
	// Resolution — только ResolutionRaw (пустое — сырые показания).
	Resolution Resolution
	// DataRequestID — заявка на выгрузку: шаг привязан к ней (FR-48).
	DataRequestID uuid.UUID
}

// ExportHistoryResponse — итог выгрузки истории (сообщение ExportProgress
// завершённого потока): строк записано.
type ExportHistoryResponse struct {
	RowsWritten int64
}

// PurgeTenantDataRequest — сообщение PurgeTenantDataRequest.
type PurgeTenantDataRequest struct {
	TenantID      uuid.UUID
	DataRequestID uuid.UUID
}

// PurgeTenantDataResponse — сообщение PurgeTenantDataResponse: строк
// удалено по уровням; AlreadyPurged — удалять было нечего.
type PurgeTenantDataResponse struct {
	DeletedReadings int64
	DeletedHourly   int64
	DeletedDaily    int64
	AlreadyPurged   bool
}

// ExportRow — показание в выгрузке.
type ExportRow = domain.ExportRow

// TimeRange — alveola.common.v1.TimeRange: полуоткрытый интервал
// [From, To).
type TimeRange struct {
	From time.Time
	To   time.Time
}

// GetHistoryRequest — сообщение GetHistoryRequest.
type GetHistoryRequest struct {
	TenantID   uuid.UUID
	DeviceID   uuid.UUID
	Range      TimeRange
	Resolution Resolution
	// MaxPoints — предел числа точек; 0 — DefaultMaxPoints.
	MaxPoints int32
}

// GetHistoryResponse — сообщение GetHistoryResponse. Заполнен ровно один
// из рядов: Raw для ResolutionRaw, Aggregated — для часов и суток.
type GetHistoryResponse struct {
	DeviceID   uuid.UUID
	Resolution Resolution
	// AQIFormulaVersions — версии методики, встреченные в окне, по
	// возрастанию; пустой ряд — пустой перечень.
	AQIFormulaVersions []int32
	// Comparable — false, если окно охватывает больше одной версии.
	Comparable bool
	// AvailableFrom — начало периода, доступного по тарифу; нулевое — не
	// заполняется (окно в пределах срока и ряд не пуст).
	AvailableFrom time.Time
	Raw           []RawPoint
	Aggregated    []AggregatePoint
}
