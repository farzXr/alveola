-- +goose NO TRANSACTION
-- +goose Up
-- R0.6.5 — срок хранения по строке и агрегаты (06-data-contracts.md,
-- раздел 4.4; решение Р-7; FR-37, FR-38).
--
-- 1. TTL показаний по колонке retention_days: срок хранения — тариф
--    организации на момент записи, своя у каждой строки (Р-7). Строка,
--    вышедшая за срок, удаляется при слиянии частей.
-- 2. Часовые и суточные агрегаты — AggregatingMergeTree с
--    материализованными представлениями; суточные строятся из часовых
--    (одно показание обрабатывается одним представлением). Версия
--    методики AQI — в ключе группировки (06, раздел 5.4). У агрегатов
--    собственный TTL по сроку тех же строк (SimpleAggregateFunction(max)).
--
-- Отличия одноузловой топологии R0–R1 (как у 0030401): движки без
-- Replicated и без ON CLUSTER, распределённых таблиц *_dist нет — запросы
-- идут в локальные таблицы до шардирования (R2.1.3).
--
-- Порядок: таблицы → перенос накопленных показаний в агрегаты →
-- представления. Перенос выполняется ДО создания представлений: иначе
-- показание, записанное между созданием представления и переносом,
-- попало бы в агрегат дважды (повторная вставка в AggregatingMergeTree
-- складывается с состоянием: samples удваивается, среднее смещается — 06,
-- раздел 4.4, «Восстановление и пересчёт»). Показание, записанное между
-- переносом и созданием представления (доли секунды), в агрегат не
-- попадает; его вернёт пересчёт агрегатов заменой партиции
-- (RecalculateAggregates, R1).

-- toDateTime(observed_at), а не observed_at, как в 06, раздел 4.4: TTL
-- принимает только Date и DateTime («TTL expression result column should
-- have DateTime or Date type, but has DateTime64(3, 'UTC')»). Точность до
-- секунды для срока в сутках не важна.
ALTER TABLE readings MODIFY TTL toDateTime(observed_at) + toIntervalDay(retention_days) DELETE;

CREATE TABLE readings_hourly
(
    tenant_id           UUID,
    device_id           UUID,
    hour                DateTime('UTC') CODEC(DoubleDelta, ZSTD(1)),
    aqi_formula_version UInt8,
    site_id             SimpleAggregateFunction(anyLast, Nullable(UUID)),
    retention_days      SimpleAggregateFunction(max, UInt16),
    co2_avg             AggregateFunction(avg, Float32),
    co2_max             AggregateFunction(max, Float32),
    temperature_avg     AggregateFunction(avg, Float32),
    temperature_max     AggregateFunction(max, Float32),
    humidity_avg        AggregateFunction(avg, Float32),
    humidity_max        AggregateFunction(max, Float32),
    aqi_avg             AggregateFunction(avg, UInt16),
    aqi_max             AggregateFunction(max, UInt16),
    samples             AggregateFunction(count)
)
ENGINE = AggregatingMergeTree
PARTITION BY toYYYYMM(hour)
ORDER BY (tenant_id, device_id, aqi_formula_version, hour)
TTL hour + toIntervalDay(retention_days) DELETE;

CREATE TABLE readings_daily
(
    tenant_id           UUID,
    device_id           UUID,
    day                 Date CODEC(DoubleDelta, ZSTD(1)),
    aqi_formula_version UInt8,
    site_id             SimpleAggregateFunction(anyLast, Nullable(UUID)),
    retention_days      SimpleAggregateFunction(max, UInt16),
    co2_avg             AggregateFunction(avg, Float32),
    co2_max             AggregateFunction(max, Float32),
    temperature_avg     AggregateFunction(avg, Float32),
    temperature_max     AggregateFunction(max, Float32),
    humidity_avg        AggregateFunction(avg, Float32),
    humidity_max        AggregateFunction(max, Float32),
    aqi_avg             AggregateFunction(avg, UInt16),
    aqi_max             AggregateFunction(max, UInt16),
    samples             AggregateFunction(count)
)
ENGINE = AggregatingMergeTree
-- В 06, раздел 4.4, — toYYYY(day): такой функции в ClickHouse нет
-- («Unknown function toYYYY»); год даты — toYear.
PARTITION BY toYear(day)
ORDER BY (tenant_id, device_id, aqi_formula_version, day)
TTL day + toIntervalDay(retention_days) DELETE;

INSERT INTO readings_hourly
SELECT
    tenant_id,
    device_id,
    toStartOfHour(observed_at)     AS hour,
    aqi_formula_version,
    anyLastSimpleState(site_id)    AS site_id,
    maxSimpleState(retention_days) AS retention_days,
    avgState(co2_ppm)              AS co2_avg,
    maxState(co2_ppm)              AS co2_max,
    avgState(temperature_c)        AS temperature_avg,
    maxState(temperature_c)        AS temperature_max,
    avgState(humidity_pct)         AS humidity_avg,
    maxState(humidity_pct)         AS humidity_max,
    avgState(aqi)                  AS aqi_avg,
    maxState(aqi)                  AS aqi_max,
    countState()                   AS samples
FROM (SELECT * FROM readings FINAL)
GROUP BY tenant_id, device_id, hour, aqi_formula_version;

INSERT INTO readings_daily
SELECT
    tenant_id,
    device_id,
    toDate(hour)                       AS day,
    aqi_formula_version,
    anyLastSimpleState(site_id)        AS site_id,
    maxSimpleState(retention_days)     AS retention_days,
    avgMergeState(co2_avg)             AS co2_avg,
    maxMergeState(co2_max)             AS co2_max,
    avgMergeState(temperature_avg)     AS temperature_avg,
    maxMergeState(temperature_max)     AS temperature_max,
    avgMergeState(humidity_avg)        AS humidity_avg,
    maxMergeState(humidity_max)        AS humidity_max,
    avgMergeState(aqi_avg)             AS aqi_avg,
    maxMergeState(aqi_max)             AS aqi_max,
    countMergeState(samples)           AS samples
FROM readings_hourly
GROUP BY tenant_id, device_id, day, aqi_formula_version;

-- Алиасы колонок обязательны: представление с TO сопоставляет результат
-- с колонками целевой таблицы по имени (06, раздел 4.4).
CREATE MATERIALIZED VIEW readings_hourly_mv TO readings_hourly AS
SELECT
    tenant_id,
    device_id,
    toStartOfHour(observed_at)     AS hour,
    aqi_formula_version,
    anyLastSimpleState(site_id)    AS site_id,
    maxSimpleState(retention_days) AS retention_days,
    avgState(co2_ppm)              AS co2_avg,
    maxState(co2_ppm)              AS co2_max,
    avgState(temperature_c)        AS temperature_avg,
    maxState(temperature_c)        AS temperature_max,
    avgState(humidity_pct)         AS humidity_avg,
    maxState(humidity_pct)         AS humidity_max,
    avgState(aqi)                  AS aqi_avg,
    maxState(aqi)                  AS aqi_max,
    countState()                   AS samples
FROM readings
GROUP BY tenant_id, device_id, hour, aqi_formula_version;

-- Суточные агрегаты строятся из ЧАСОВЫХ: состояния объединяются через
-- -MergeState, а не пересчитываются из показаний.
CREATE MATERIALIZED VIEW readings_daily_mv TO readings_daily AS
SELECT
    tenant_id,
    device_id,
    toDate(hour)                       AS day,
    aqi_formula_version,
    anyLastSimpleState(site_id)        AS site_id,
    maxSimpleState(retention_days)     AS retention_days,
    avgMergeState(co2_avg)             AS co2_avg,
    maxMergeState(co2_max)             AS co2_max,
    avgMergeState(temperature_avg)     AS temperature_avg,
    maxMergeState(temperature_max)     AS temperature_max,
    avgMergeState(humidity_avg)        AS humidity_avg,
    maxMergeState(humidity_max)        AS humidity_max,
    avgMergeState(aqi_avg)             AS aqi_avg,
    maxMergeState(aqi_max)             AS aqi_max,
    countMergeState(samples)           AS samples
FROM readings_hourly
GROUP BY tenant_id, device_id, day, aqi_formula_version;

-- +goose Down
DROP VIEW readings_daily_mv;
DROP VIEW readings_hourly_mv;
DROP TABLE readings_daily;
DROP TABLE readings_hourly;
ALTER TABLE readings REMOVE TTL;
