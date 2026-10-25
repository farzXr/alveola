package chquery

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"

	"alveola/internal/telemetry/aggregation/app/history"
	"alveola/internal/telemetry/aggregation/domain"
)

var _ history.Reader = (*Reader)(nil)

// rawQuery — сырые показания устройства за окно (06-data-contracts.md,
// раздел 4.4, «Что читает каждый уровень»: колонки напрямую, предикат
// observed_at). FINAL — схлопывание дубликатов ReplacingMergeTree, ещё не
// слитых (10i/05, finalRule: «выбран первый для окна сырые показания —
// объём ограничен сутками»). Показания из буфера устройства в истории
// есть: это измерения, пришедшие с опозданием, а не текущее состояние.
const rawQuery = `
SELECT observed_at, co2_ppm, temperature_c, humidity_pct, aqi, toString(aqi_dominant_metric), aqi_formula_version
FROM readings_dist FINAL
WHERE tenant_id = @tenant_id AND device_id = @device_id AND observed_at >= @from AND observed_at < @to
ORDER BY observed_at
LIMIT @limit`

const countRawQuery = `
SELECT count()
FROM readings_dist FINAL
WHERE tenant_id = @tenant_id AND device_id = @device_id AND observed_at >= @from AND observed_at < @to`

// aggregateQuery — агрегаты: состояния завершаются функциями -Merge,
// группировка — по ключу сортировки таблицы, включая версию методики
// (10i/05, aggregateStateRule): строки одного часа до слияния частей
// сливаются в одну точку, а версии не смешиваются. Предикат — по колонке
// интервала (hour, day), не по observed_at. maxMerge колонки Float32
// возвращает Float32 — toFloat64 приводит все значения к одному типу.
//
// %[1]s — таблица, %[2]s — колонка интервала, %[3]s — её начало как
// DateTime, %[4]s — начало окна, округлённое до интервала вниз (интервал,
// частично попавший в окно, входит целиком; сравнение — с колонкой того
// же типа): из закрытого перечня ниже, не из ввода (10i README,
// следствие 1).
const aggregateQuery = `
SELECT %[3]s AS bucket, aqi_formula_version,
       avgMerge(co2_avg), toFloat64(maxMerge(co2_max)),
       avgMerge(temperature_avg), toFloat64(maxMerge(temperature_max)),
       avgMerge(humidity_avg), toFloat64(maxMerge(humidity_max)),
       avgMerge(aqi_avg), toFloat64(maxMerge(aqi_max)),
       countMerge(samples)
FROM %[1]s
WHERE tenant_id = @tenant_id AND device_id = @device_id AND %[2]s >= %[4]s AND %[3]s < @to
GROUP BY tenant_id, device_id, aqi_formula_version, %[2]s
ORDER BY bucket, aqi_formula_version
LIMIT @limit`

// aggregateSources — таблица, колонка интервала, начало интервала как
// DateTime и начало окна, округлённое до интервала (10i/05, sourceTemplates).
var aggregateSources = map[domain.Resolution]struct{ table, column, start, from string }{
	domain.ResolutionHour: {"readings_hourly_dist", "hour", "hour", "toStartOfHour(@from)"},
	domain.ResolutionDay:  {"readings_daily_dist", "day", "toDateTime(day, 'UTC')", "toDate(@from)"},
}

func (r *Reader) context(ctx context.Context) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": int(maxExecutionTime.Seconds()),
	}))
}

func scope(tenantID, deviceID uuid.UUID, from, to time.Time) []any {
	return []any{
		clickhouse.Named("tenant_id", tenantID), clickhouse.Named("device_id", deviceID),
		clickhouse.Named("from", from), clickhouse.Named("to", to),
	}
}

// Raw — сырые показания [from, to), не больше limit.
func (r *Reader) Raw(ctx context.Context, tenantID, deviceID uuid.UUID, from, to time.Time, limit int) ([]domain.RawPoint, error) {
	if tenantID == uuid.Nil {
		return nil, fmt.Errorf("chquery: история без организации")
	}
	rows, err := r.conn.Query(r.context(ctx), rawQuery,
		append(scope(tenantID, deviceID, from, to), clickhouse.Named("limit", limit))...)
	if err != nil {
		return nil, fmt.Errorf("chquery: сырые показания: %w", err)
	}
	defer rows.Close() //nolint:errcheck // ошибка чтения возвращает rows.Err
	var out []domain.RawPoint
	for rows.Next() {
		var (
			p              domain.RawPoint
			co2, temp, hum float32
			aqi            uint16
			dominant       string
			formula        uint8
		)
		if err := rows.Scan(&p.ObservedAt, &co2, &temp, &hum, &aqi, &dominant, &formula); err != nil {
			return nil, fmt.Errorf("chquery: разбор показания: %w", err)
		}
		p.ObservedAt = p.ObservedAt.UTC()
		p.CO2PPM, p.TemperatureC, p.HumidityPct = float64(co2), float64(temp), float64(hum)
		p.AQI, p.AQIDominantMetric, p.AQIFormulaVersion = int32(aqi), domain.Metric(dominant), int32(formula)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("chquery: чтение показаний: %w", err)
	}
	return out, nil
}

// CountRaw — число сырых показаний [from, to).
func (r *Reader) CountRaw(ctx context.Context, tenantID, deviceID uuid.UUID, from, to time.Time) (int64, error) {
	if tenantID == uuid.Nil {
		return 0, fmt.Errorf("chquery: история без организации")
	}
	var n uint64
	if err := r.conn.QueryRow(r.context(ctx), countRawQuery, scope(tenantID, deviceID, from, to)...).Scan(&n); err != nil {
		return 0, fmt.Errorf("chquery: число показаний: %w", err)
	}
	return int64(n), nil // #nosec G115 -- показаний устройства за сутки — тысячи
}

// Aggregated — агрегаты разрешения res, начинающиеся в [from, to) с
// началом окна, округлённым до интервала вниз, не больше limit.
func (r *Reader) Aggregated(ctx context.Context, tenantID, deviceID uuid.UUID, res domain.Resolution, from, to time.Time,
	limit int) ([]domain.AggregatePoint, error) {
	if tenantID == uuid.Nil {
		return nil, fmt.Errorf("chquery: история без организации")
	}
	src, ok := aggregateSources[res]
	if !ok {
		return nil, fmt.Errorf("chquery: разрешение %s не агрегат", res)
	}
	query := fmt.Sprintf(aggregateQuery, src.table, src.column, src.start, src.from)
	rows, err := r.conn.Query(r.context(ctx), query,
		append(scope(tenantID, deviceID, from, to), clickhouse.Named("limit", limit))...)
	if err != nil {
		return nil, fmt.Errorf("chquery: агрегаты %s: %w", src.table, err)
	}
	defer rows.Close() //nolint:errcheck // ошибка чтения возвращает rows.Err
	var out []domain.AggregatePoint
	for rows.Next() {
		var (
			p       domain.AggregatePoint
			formula uint8
			samples uint64
		)
		if err := rows.Scan(&p.BucketStart, &formula, &p.CO2PPM.Avg, &p.CO2PPM.Max, &p.TemperatureC.Avg,
			&p.TemperatureC.Max, &p.HumidityPct.Avg, &p.HumidityPct.Max, &p.AQI.Avg, &p.AQI.Max, &samples); err != nil {
			return nil, fmt.Errorf("chquery: разбор агрегата: %w", err)
		}
		p.BucketStart = p.BucketStart.UTC()
		p.AQIFormulaVersion = int32(formula)
		p.Samples = int64(samples) // #nosec G115 -- показаний за сутки — тысячи
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("chquery: чтение агрегатов: %w", err)
	}
	return out, nil
}
