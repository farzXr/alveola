package chquery

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"

	"alveola/internal/telemetry/aggregation/app/lifecycle"
	"alveola/internal/telemetry/aggregation/domain"
)

var _ lifecycle.Exporter = (*Reader)(nil)

// exportExecutionTime — предел времени запроса выгрузки: годовая история
// организации читается потоком минуты, а не секунды, как экраны
// (maxExecutionTime).
const exportExecutionTime = 30 * time.Minute

// exportQuery — сырые показания организации (FR-46). FINAL схлопывает
// дубликаты ReplacingMergeTree, ещё не слитые: в выгрузке показание не
// повторяется. Порядок — ключ сортировки таблицы, чтение идёт потоком.
// %s — дополнительные условия из закрытого перечня ниже.
const exportQuery = `
SELECT device_id, site_id, observed_at, measured_at, co2_ppm, temperature_c, humidity_pct, aqi,
       toString(aqi_dominant_metric), aqi_formula_version, buffered
FROM readings_dist FINAL
WHERE tenant_id = @tenant_id%s
ORDER BY tenant_id, device_id, observed_at`

// ExportRaw — lifecycle.Exporter. Предикат по организации обязателен
// (изоляция в ClickHouse держится на дисциплине запроса, 10i README).
func (r *Reader) ExportRaw(ctx context.Context, tenantID uuid.UUID, deviceIDs []uuid.UUID, from, to time.Time,
	fn func(domain.ExportRow) error) error {
	if tenantID == uuid.Nil {
		return fmt.Errorf("chquery: выгрузка без организации")
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": int(exportExecutionTime.Seconds()),
	}))
	args := []any{clickhouse.Named("tenant_id", tenantID)}
	var where strings.Builder
	if len(deviceIDs) > 0 {
		where.WriteString(" AND device_id IN @devices")
		args = append(args, clickhouse.Named("devices", deviceIDs))
	}
	if !from.IsZero() {
		where.WriteString(" AND observed_at >= @from")
		args = append(args, clickhouse.Named("from", from))
	}
	if !to.IsZero() {
		where.WriteString(" AND observed_at < @to")
		args = append(args, clickhouse.Named("to", to))
	}
	rows, err := r.conn.Query(ctx, fmt.Sprintf(exportQuery, where.String()), args...)
	if err != nil {
		return fmt.Errorf("chquery: выгрузка показаний: %w", err)
	}
	defer rows.Close() //nolint:errcheck // ошибка чтения — rows.Err
	for rows.Next() {
		var (
			row      domain.ExportRow
			site     *uuid.UUID
			measured sql.Null[time.Time]
			buffered uint8
		)
		if err := rows.Scan(&row.DeviceID, &site, &row.ObservedAt, &measured, &row.CO2PPM, &row.TemperatureC,
			&row.HumidityPct, &row.AQI, &row.AQIDominantMetric, &row.AQIFormulaVersion, &buffered); err != nil {
			return fmt.Errorf("chquery: выгрузка показаний: %w", err)
		}
		if site != nil {
			row.SiteID = *site
		}
		row.MeasuredAt, row.Buffered = measured.V, buffered != 0
		if err := fn(row); err != nil {
			return err
		}
	}
	return rows.Err()
}
