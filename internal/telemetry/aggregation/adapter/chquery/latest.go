// Package chquery — запросы модуля telemetry/aggregation к ClickHouse
// (C4 L4 10i/05-query-builder.puml, 10i/06-clickhouse-reader.puml).
//
// В ClickHouse нет политики на уровне строк: изоляция организаций здесь
// держится на ОБЯЗАТЕЛЬНОМ предикате tenant_id = ? в каждом запросе,
// даже когда перечень устройств уже ограничен (10i README, «Единственное
// место системы, где изоляция держится на дисциплине запроса»). Значения
// подставляются только параметрами драйвера, у каждого запроса есть LIMIT
// и предел времени выполнения.
//
// Запросы — только к распределённым таблицам *_dist (06-data-contracts.md,
// раздел 4.4, «Что читает каждый уровень»; 10i/05, distributedTableRule):
// локальная таблица на шардированном кластере (R2.1.3) вернула бы данные
// одного шарда — часть организаций. FINAL и агрегатные функции -Merge
// распределённая таблица выполняет на шардах, данные организации лежат в
// одном шарде (ключ шардирования — tenant_id).
package chquery

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"

	"alveola/internal/telemetry/aggregation/app/latest"
	"alveola/internal/telemetry/aggregation/domain"
)

// maxExecutionTime — предел выполнения запроса дашборда на стороне
// ClickHouse (10i/05, Query.Settings): запрос основного экрана, не
// уложившийся в несколько секунд, полезнее прервать, чем ждать.
const maxExecutionTime = 5 * time.Second

// Reader — чтение показаний из ClickHouse.
type Reader struct {
	conn driver.Conn
}

var _ latest.Reader = (*Reader)(nil)

// New возвращает читателя поверх соединения с базой телеметрии.
func New(conn driver.Conn) *Reader { return &Reader{conn: conn} }

// latestQuery — последнее показание каждого устройства организации.
//
//   - Предикат tenant_id = ? — всегда, и он же ведущая колонка ключа
//     сортировки: читаются только гранулы организации.
//   - Показание из буфера устройства (buffered = 1) не текущее: оно
//     измерено до потери связи и пришло позже (BR-22).
//   - argMax по КОРТЕЖУ, а не по каждой колонке: argMax пропускает NULL в
//     аргументе, и для устройства, снятого с площадки, по отдельности
//     вернулась бы прежняя площадка от более старого показания. Кортеж
//     NULL не бывает, и все поля берутся из одной строки.
//   - Дубликат строки ReplacingMergeTree до слияния частей (повторная
//     вставка при доставке «не менее одного раза») результата не меняет:
//     у него тот же observed_at и те же значения (10i/05, finalRule —
//     агрегация, устойчивая к дубликату).
//   - Псевдоним максимума — last_observed_at, а не observed_at: ClickHouse
//     подставляет псевдоним вместо одноимённой колонки, и argMax(…,
//     observed_at) стал бы агрегатом внутри агрегата (ошибка 184).
//
// %s — необязательное условие по перечню устройств: оно собирается из
// постоянной строки, значения идут параметрами.
const latestQuery = `
SELECT device_id,
       last_observed_at AS observed_at,
       tupleElement(last, 1) AS site_id,
       tupleElement(last, 2) AS room,
       tupleElement(last, 3) AS co2_ppm,
       tupleElement(last, 4) AS temperature_c,
       tupleElement(last, 5) AS humidity_pct,
       tupleElement(last, 6) AS aqi,
       toString(tupleElement(last, 7)) AS aqi_dominant_metric,
       tupleElement(last, 8) AS aqi_formula_version
FROM (
    SELECT device_id,
           max(observed_at) AS last_observed_at,
           argMax((site_id, room, co2_ppm, temperature_c, humidity_pct, aqi, aqi_dominant_metric,
                   aqi_formula_version), observed_at) AS last
    FROM readings_dist
    WHERE tenant_id = @tenant_id AND buffered = 0%s
    GROUP BY device_id
)
ORDER BY device_id
LIMIT @limit`

// Latest — последнее показание каждого устройства организации tenantID
// (или каждого из deviceIDs), не больше limit устройств.
func (r *Reader) Latest(ctx context.Context, tenantID uuid.UUID, deviceIDs []uuid.UUID, limit int) ([]domain.LatestReading, error) {
	if tenantID == uuid.Nil {
		// Защита от вызова в обход прикладного слоя: запрос без
		// организации не выполняется вовсе.
		return nil, fmt.Errorf("chquery: запрос показаний без организации")
	}
	args := []any{clickhouse.Named("tenant_id", tenantID), clickhouse.Named("limit", limit)}
	devices := ""
	if len(deviceIDs) > 0 {
		devices = " AND device_id IN @device_ids"
		args = append(args, clickhouse.Named("device_ids", deviceIDs))
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"max_execution_time": int(maxExecutionTime.Seconds()),
	}))
	rows, err := r.conn.Query(ctx, fmt.Sprintf(latestQuery, devices), args...)
	if err != nil {
		return nil, fmt.Errorf("chquery: последние показания: %w", err)
	}
	defer rows.Close() //nolint:errcheck // ошибка чтения возвращает rows.Err

	var out []domain.LatestReading
	for rows.Next() {
		var (
			lr             domain.LatestReading
			site           *uuid.UUID
			room           *string
			co2, temp, hum float32
			aqi            uint16
			dominant       string
			formula        uint8
		)
		if err := rows.Scan(&lr.DeviceID, &lr.Point.ObservedAt, &site, &room, &co2, &temp, &hum,
			&aqi, &dominant, &formula); err != nil {
			return nil, fmt.Errorf("chquery: разбор показания: %w", err)
		}
		if site != nil {
			lr.SiteID = *site
		}
		if room != nil {
			lr.Room = *room
		}
		lr.Point.ObservedAt = lr.Point.ObservedAt.UTC()
		lr.Point.CO2PPM, lr.Point.TemperatureC, lr.Point.HumidityPct = float64(co2), float64(temp), float64(hum)
		lr.Point.AQI = int32(aqi)
		lr.Point.AQIDominantMetric = domain.Metric(dominant)
		lr.Point.AQIFormulaVersion = int32(formula)
		out = append(out, lr)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("chquery: чтение показаний: %w", err)
	}
	return out, nil
}
