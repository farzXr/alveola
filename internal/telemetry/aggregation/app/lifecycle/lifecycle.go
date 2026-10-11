// Package lifecycle — шаги жизненного цикла данных телеметрии, которые
// вызывает планировщик (aggregation.proto: «Шаги жизненного цикла данных
// (вызывает планировщик)»). Объём R0.6.5 — UpdateRetention (решение Р-7):
// смена срока хранения существующих показаний при смене тарифа или
// переопределении срока. Выгрузка истории (FR-46) — R1.5.2; удаление
// данных организации (FR-47) — R1.5.3 (PurgeTenantData); пересчёт
// агрегатов — R1.
package lifecycle

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/google/uuid"

	"alveola/internal/platform/apperr"
	"alveola/internal/telemetry/aggregation/domain"
	"alveola/internal/telemetry/aggregation/port"
)

// Store — изменение срока хранения в хранилище (adapter/chquery).
type Store interface {
	// UpdateRetention переписывает retention_days строк организации во
	// всех трёх уровнях и запускает пересчёт времени жизни; возвращает
	// число строк показаний со сроком, отличным от нового, и признак
	// запущенного пересчёта (false — менять нечего).
	UpdateRetention(ctx context.Context, tenantID uuid.UUID, days uint16) (int64, bool, error)
	// PurgeTenant удаляет строки организации во всех трёх уровнях и
	// возвращает, сколько их было в каждом.
	PurgeTenant(ctx context.Context, tenantID uuid.UUID) (readings, hourly, daily int64, err error)
}

// Exporter — чтение показаний организации для выгрузки
// (adapter/chquery): по устройствам и времени, по одному показанию в fn.
type Exporter interface {
	ExportRaw(ctx context.Context, tenantID uuid.UUID, deviceIDs []uuid.UUID, from, to time.Time,
		fn func(domain.ExportRow) error) error
}

// Service — шаги жизненного цикла.
type Service struct {
	store    Store
	exporter Exporter
}

// New собирает сервис; exporter — nil, если выгрузка не нужна (служебные
// подкоманды).
func New(store Store, exporter Exporter) *Service { return &Service{store: store, exporter: exporter} }

// exportHeader — колонки CSV выгрузки показаний.
var exportHeader = []string{"device_id", "site_id", "observed_at", "measured_at", "co2_ppm", "temperature_c",
	"humidity_pct", "aqi", "aqi_dominant_metric", "aqi_formula_version", "buffered"}

// ExportHistory — CSV показаний организации (FR-46). Время — RFC 3339 с
// миллисекундами в UTC; значения — как хранятся (float32 без округления
// до отображаемого вида, 06-data-contracts.md, раздел 3.2); пустая
// площадка и время измерения — пустые ячейки.
func (s *Service) ExportHistory(ctx context.Context, req port.ExportHistoryRequest, w io.Writer) (port.ExportHistoryResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.ExportHistoryResponse{}, apperr.New(apperr.Invalid, "aggregation: не задана организация")
	}
	if req.Resolution != "" && req.Resolution != domain.ResolutionRaw {
		return port.ExportHistoryResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/resolution", Detail: "выгрузка — только сырые показания", Code: "invalid-enum"})
	}
	if s.exporter == nil {
		return port.ExportHistoryResponse{}, apperr.New(apperr.Unavailable, "aggregation: выгрузка не подключена")
	}
	out := csv.NewWriter(w)
	if err := out.Write(exportHeader); err != nil {
		return port.ExportHistoryResponse{}, err
	}
	var rows int64
	err := s.exporter.ExportRaw(ctx, req.TenantID, req.DeviceIDs, req.Range.From, req.Range.To, func(r domain.ExportRow) error {
		rows++
		return out.Write(exportRecord(r))
	})
	if err == nil {
		out.Flush()
		err = out.Error()
	}
	if err != nil {
		return port.ExportHistoryResponse{RowsWritten: rows}, fmt.Errorf("aggregation: выгрузка показаний: %w", err)
	}
	return port.ExportHistoryResponse{RowsWritten: rows}, nil
}

func exportRecord(r domain.ExportRow) []string {
	site, measured := "", ""
	if r.SiteID != uuid.Nil {
		site = r.SiteID.String()
	}
	if !r.MeasuredAt.IsZero() {
		measured = r.MeasuredAt.UTC().Format(exportTime)
	}
	return []string{
		r.DeviceID.String(), site, r.ObservedAt.UTC().Format(exportTime), measured,
		strconv.FormatFloat(float64(r.CO2PPM), 'g', -1, 32),
		strconv.FormatFloat(float64(r.TemperatureC), 'g', -1, 32),
		strconv.FormatFloat(float64(r.HumidityPct), 'g', -1, 32),
		strconv.FormatUint(uint64(r.AQI), 10), r.AQIDominantMetric,
		strconv.FormatUint(uint64(r.AQIFormulaVersion), 10), strconv.FormatBool(r.Buffered),
	}
}

// exportTime — RFC 3339 с миллисекундами (точность DateTime64(3)).
const exportTime = "2006-01-02T15:04:05.000Z07:00"

// UpdateRetention — новый срок хранения существующих показаний
// организации (Р-7): без него при понижении тарифа старые строки хранятся
// дольше оплаченного, а при повышении удаляются раньше, чем интерфейс их
// обещает (06-data-contracts.md, раздел 4.4). Операция асинхронна
// (MaterializationStarted) и идемпотентна: повтор с тем же сроком ничего
// не меняет.
func (s *Service) UpdateRetention(ctx context.Context, req port.UpdateRetentionRequest) (port.UpdateRetentionResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.UpdateRetentionResponse{}, apperr.New(apperr.Invalid, "aggregation: не задана организация")
	}
	if !domain.ValidRetention(req.RetentionDays) {
		return port.UpdateRetentionResponse{}, apperr.InvalidInput(apperr.Violation{
			Pointer: "/retention_days", Detail: fmt.Sprintf("от 1 до %d суток", domain.MaxRetentionDays), Code: "out_of_range"})
	}
	n, started, err := s.store.UpdateRetention(ctx, req.TenantID, uint16(req.RetentionDays)) // #nosec G115 -- диапазон проверен выше
	if err != nil {
		return port.UpdateRetentionResponse{}, err
	}
	return port.UpdateRetentionResponse{AffectedRows: n, MaterializationStarted: started}, nil
}

// PurgeTenantData — удаление показаний и агрегатов организации (FR-47).
// Агрегаты удаляются вместе с показаниями: материализованные
// представления удалений не видят (06-data-contracts.md, раздел 4.4), и
// без явного удаления часовые и суточные строки пережили бы показания.
func (s *Service) PurgeTenantData(ctx context.Context, req port.PurgeTenantDataRequest) (port.PurgeTenantDataResponse, error) {
	if req.TenantID == uuid.Nil {
		return port.PurgeTenantDataResponse{}, apperr.New(apperr.Invalid, "aggregation: не задана организация")
	}
	readings, hourly, daily, err := s.store.PurgeTenant(ctx, req.TenantID)
	if err != nil {
		return port.PurgeTenantDataResponse{}, fmt.Errorf("aggregation: удаление показаний организации: %w", err)
	}
	return port.PurgeTenantDataResponse{DeletedReadings: readings, DeletedHourly: hourly, DeletedDaily: daily,
		AlreadyPurged: readings+hourly+daily == 0}, nil
}
