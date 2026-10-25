package chquery

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// Пересчёт агрегатов заменой партиции (R2.1.3; 06-data-contracts.md,
// раздел 4.4, «Пересчёт агрегатов выполняется заменой партиции»;
// 12-deployment-plan.md, раздел 4.1). Повторная вставка показаний —
// восстановление ClickHouse из копии и повтор событий после неё —
// складывается в AggregatingMergeTree с уже учтённым: представление
// срабатывает на каждой вставке, а показание, бывшее в копии и
// повторённое, readings схлопывает (ReplacingMergeTree), агрегаты — нет.
// Поэтому агрегаты затронутых партиций считаются заново из показаний
// (FINAL — без несхлопнутых повторов) и замещают прежние целиком.
//
// Таблицы пересчёта — реплицируемые, на всех узлах (ON CLUSTER): замену
// партиции реплицируемой таблицы выполняет одна реплика шарда, и
// источник должен быть одинаков на обеих — нереплицируемая таблица
// пересчёта, заполненная вставкой в одну реплику, на другой была бы
// пуста. Вставка — parallel_distributed_insert_select = 2: каждый шард
// считает агрегаты из своих показаний в свою таблицу пересчёта (ключ
// шардирования у показаний и агрегатов один — tenant_id), данные между
// узлами не передаются.
//
// Пересчёт — служебная операция восстановления (alveola data
// replay-telemetry): без LIMIT и предела времени запросов дашборда, при
// остановленном приёме — показание, записанное между расчётом и заменой,
// в агрегаты заменённой партиции не попало бы.

// rebuildKey — ключ агрегата до периода (ORDER BY таблиц агрегатов,
// 0210301).
const rebuildKey = "tenant_id, device_id, aqi_formula_version"

// rebuildLevel — уровень агрегатов: таблица, колонка периода и её
// выражение по показаниям (как в представлениях миграции 0210301), ключ
// партиции таблицы и соответствующее выражение по показаниям.
type rebuildLevel struct {
	table, column, period, partitionBy, readingsPartition string
	// partition — партиция уровня по месяцу показаний YYYYMM.
	partition func(month int) int
}

var rebuildLevels = []rebuildLevel{
	{
		table: "readings_hourly", column: "hour", period: "toStartOfHour(observed_at)",
		partitionBy: "toYYYYMM(hour)", readingsPartition: "toYYYYMM(observed_at)",
		partition: func(month int) int { return month },
	},
	{
		// Сутки представления — toDate(hour) часа показания в UTC.
		table: "readings_daily", column: "day", period: "toDate(toStartOfHour(observed_at))",
		partitionBy: "toYear(day)", readingsPartition: "toYear(observed_at)",
		partition: func(month int) int { return month / 100 },
	},
}

// rebuildStates — состояния агрегатов в порядке колонок таблиц
// readings_hourly и readings_daily (0210301) после ключа и периода.
const rebuildStates = `anyLastSimpleState(site_id), maxSimpleState(retention_days),
	avgState(co2_ppm), maxState(co2_ppm), avgState(temperature_c), maxState(temperature_c),
	avgState(humidity_pct), maxState(humidity_pct), avgState(aqi), maxState(aqi), countState()`

// RebuildAggregates пересчитывает часовые агрегаты месяцев months
// (YYYYMM, месяцы observed_at повторённых показаний) и суточные — их лет
// из показаний и замещает ими партиции агрегатов. Повтор безопасен:
// таблицы пересчёта, оставшиеся от прерванного запуска, удаляются.
func (r *Reader) RebuildAggregates(ctx context.Context, months []int) error {
	if len(months) == 0 {
		return nil
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"parallel_distributed_insert_select": 2,
		"distributed_foreground_insert":      1,
	}))
	for _, l := range rebuildLevels {
		var parts []int
		for _, m := range months {
			if p := l.partition(m); !slices.Contains(parts, p) {
				parts = append(parts, p)
			}
		}
		slices.Sort(parts)
		if err := r.rebuild(ctx, l, parts); err != nil {
			return err
		}
	}
	return nil
}

func (r *Reader) rebuild(ctx context.Context, l rebuildLevel, parts []int) error {
	tmp := l.table + "_rebuild"
	drop := func() error {
		for _, t := range []string{tmp + "_dist", tmp} {
			if err := r.conn.Exec(ctx, "DROP TABLE IF EXISTS "+t+onCluster+" SYNC"); err != nil {
				return fmt.Errorf("chquery: удаление %s: %w", t, err)
			}
		}
		return nil
	}
	if err := drop(); err != nil {
		return err
	}
	// Имена таблиц и выражения — из постоянного перечня rebuildLevels,
	// номера партиций — целые: подстановки в текст запроса не из ввода.
	for _, q := range []string{
		"CREATE TABLE " + tmp + onCluster + " AS " + l.table +
			" ENGINE = ReplicatedAggregatingMergeTree('/clickhouse/tables/{shard}/{database}/{table}', '{replica}')" +
			" PARTITION BY " + l.partitionBy + " ORDER BY (" + rebuildKey + ", " + l.column + ")",
		"CREATE TABLE " + tmp + "_dist" + onCluster + " AS " + tmp +
			" ENGINE = Distributed(alveola, currentDatabase(), " + tmp + ", cityHash64(tenant_id))",
	} {
		if err := r.conn.Exec(ctx, q); err != nil {
			return fmt.Errorf("chquery: таблица пересчёта %s: %w", l.table, err)
		}
	}
	in := make([]string, len(parts))
	for i, p := range parts {
		in[i] = strconv.Itoa(p)
	}
	if err := r.conn.Exec(ctx, "INSERT INTO "+tmp+"_dist SELECT tenant_id, device_id, "+
		l.period+" AS "+l.column+", aqi_formula_version, "+rebuildStates+
		" FROM readings_dist FINAL WHERE "+l.readingsPartition+" IN ("+strings.Join(in, ", ")+")"+
		" GROUP BY "+rebuildKey+", "+l.column); err != nil {
		return fmt.Errorf("chquery: пересчёт %s: %w", l.table, err)
	}
	for _, p := range in {
		if err := r.conn.Exec(ctx, "ALTER TABLE "+l.table+onCluster+" REPLACE PARTITION ID '"+p+"' FROM "+tmp); err != nil {
			return fmt.Errorf("chquery: замена партиции %s %s: %w", p, l.table, err)
		}
	}
	return drop()
}
