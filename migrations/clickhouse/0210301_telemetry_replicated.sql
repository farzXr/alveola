-- +goose NO TRANSACTION
-- +goose Up
-- R2.1.3 — кластер ClickHouse: 2 шарда × 2 реплики с ClickHouse Keeper
-- (12-deployment-plan.md, раздел 4; R2.0.4). Схема — целевая из
-- 06-data-contracts.md, раздел 4.4: реплицируемые движки, ON CLUSTER и
-- распределённые таблицы *_dist над каждым уровнем; шардирование —
-- cityHash64(tenant_id).
--
-- Отличия от 06, раздел 4.4:
--   1. Путь реплики в Keeper — /clickhouse/tables/{shard}/{database}/{table}
--      (06: …/{shard}/telemetry_readings). {database} и {table} ClickHouse
--      раскрывает при создании и хранит раскрытыми: путь не зависит от
--      последующих переименований, а базы тестов (testkit.ClickHouse — своя
--      база у каждого теста) не делят путей в одном Keeper.
--   2. База распределённой таблицы — currentDatabase(), а не telemetry:
--      имя базы в DDL не пишется (как в 0030401). ClickHouse вычисляет его
--      при создании и хранит именем.
--   3. Кластер в ON CLUSTER и Distributed — alveola: так он назван в
--      ClickHouseInstallation (deploy/staging/clickhouse.yaml), в dev и в
--      тестах (кластер из одного узла с Keeper внутри сервера:
--      deploy/compose/clickhouse/cluster.xml).
--
-- Таблицы R0–R1 — нереплицируемые и созданы на узле, где выполнялись
-- миграции (на R1 — единственный узел, на R2 — chi-…-0-0: задача миграций
-- подключается к нему, а не к общему сервису, — там и таблица версий
-- goose). Но при расширении кластера с одного узла оператор Altinity
-- копирует схему существующих таблиц на новые узлы, и до этой миграции
-- приёмник, подключённый к общему сервису, пишет показания в readings
-- любого узла. Поэтому переход — на всех узлах сразу (ON CLUSTER):
--   1. readings создаётся там, где её нет (новый кластер: таблицы R1 есть
--      только на узле миграций), — дальше на всех узлах одинаково;
--   2. представления удаляются, readings переименовывается в readings_r1 —
--      с этого момента вставка приёмника в readings отвечает ошибкой и
--      повторяется шиной (доставка подтверждается только после вставки), а
--      не пишет в таблицу, которую перенос уже прочитал; агрегаты R1
--      удаляются — они строятся заново из тех же показаний (срок хранения у
--      показаний и агрегатов один, retention_days);
--   3. реплицируемые таблицы, распределённые таблицы и представления —
--      ON CLUSTER на всех узлах;
--   4. показания всех узлов (clusterAllReplicas) переносятся вставкой в
--      readings_dist (FINAL — дубликаты, ещё не схлопнутые слиянием, не
--      переносятся): каждая строка попадает в шард своей организации, а
--      представления каждого шарда строят часовые и суточные агрегаты из
--      перенесённых показаний;
--   5. readings_r1 удаляется на всех узлах.
-- Вставка распределённой таблицы — синхронная (distributed_foreground_insert):
-- запрос возвращается после записи в шарды, и удаление readings_r1 не
-- опережает перенос.
--
-- Окно дедупликации нереплицируемого движка
-- (non_replicated_deduplication_window, 0030401) не нужно: у
-- реплицируемого оно включено по умолчанию.

CREATE TABLE IF NOT EXISTS readings ON CLUSTER alveola
(
    tenant_id           UUID,
    device_id           UUID,
    site_id             Nullable(UUID),
    room                LowCardinality(Nullable(String)),
    observed_at         DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)),
    measured_at         Nullable(DateTime64(3, 'UTC')) CODEC(DoubleDelta, ZSTD(1)),
    co2_ppm             Float32              CODEC(Gorilla, ZSTD(1)),
    temperature_c       Float32              CODEC(Gorilla, ZSTD(1)),
    humidity_pct        Float32              CODEC(Gorilla, ZSTD(1)),
    aqi                 UInt16               CODEC(T64, ZSTD(1)),
    aqi_dominant_metric Enum8('UNKNOWN' = 0, 'CO2_PPM' = 1, 'TEMPERATURE_C' = 2, 'HUMIDITY_PCT' = 3),
    aqi_formula_version UInt8,
    retention_days      UInt16,
    buffered            UInt8 DEFAULT 0
)
ENGINE = ReplacingMergeTree
PARTITION BY toYYYYMM(observed_at)
ORDER BY (tenant_id, device_id, observed_at)
TTL toDateTime(observed_at) + toIntervalDay(retention_days) DELETE
SETTINGS index_granularity = 8192, non_replicated_deduplication_window = 1000;

DROP VIEW IF EXISTS readings_daily_mv ON CLUSTER alveola SYNC;
DROP VIEW IF EXISTS readings_hourly_mv ON CLUSTER alveola SYNC;
RENAME TABLE readings TO readings_r1 ON CLUSTER alveola;
DROP TABLE IF EXISTS readings_daily ON CLUSTER alveola SYNC;
DROP TABLE IF EXISTS readings_hourly ON CLUSTER alveola SYNC;

CREATE TABLE readings ON CLUSTER alveola
(
    tenant_id           UUID,
    device_id           UUID,
    site_id             Nullable(UUID),
    room                LowCardinality(Nullable(String)),
    observed_at         DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)),
    measured_at         Nullable(DateTime64(3, 'UTC')) CODEC(DoubleDelta, ZSTD(1)),
    co2_ppm             Float32              CODEC(Gorilla, ZSTD(1)),
    temperature_c       Float32              CODEC(Gorilla, ZSTD(1)),
    humidity_pct        Float32              CODEC(Gorilla, ZSTD(1)),
    aqi                 UInt16               CODEC(T64, ZSTD(1)),
    aqi_dominant_metric Enum8('UNKNOWN' = 0, 'CO2_PPM' = 1, 'TEMPERATURE_C' = 2, 'HUMIDITY_PCT' = 3),
    aqi_formula_version UInt8,
    retention_days      UInt16,
    buffered            UInt8 DEFAULT 0
)
ENGINE = ReplicatedReplacingMergeTree('/clickhouse/tables/{shard}/{database}/{table}', '{replica}')
PARTITION BY toYYYYMM(observed_at)
ORDER BY (tenant_id, device_id, observed_at)
TTL toDateTime(observed_at) + toIntervalDay(retention_days) DELETE
SETTINGS index_granularity = 8192;

-- Распределённая таблица: шардирование по tenant_id (NFR-SCAL-1).
CREATE TABLE readings_dist ON CLUSTER alveola AS readings
ENGINE = Distributed(alveola, currentDatabase(), readings, cityHash64(tenant_id));

CREATE TABLE readings_hourly ON CLUSTER alveola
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
ENGINE = ReplicatedAggregatingMergeTree('/clickhouse/tables/{shard}/{database}/{table}', '{replica}')
PARTITION BY toYYYYMM(hour)
ORDER BY (tenant_id, device_id, aqi_formula_version, hour)
TTL hour + toIntervalDay(retention_days) DELETE;

CREATE TABLE readings_hourly_dist ON CLUSTER alveola AS readings_hourly
ENGINE = Distributed(alveola, currentDatabase(), readings_hourly, cityHash64(tenant_id));

CREATE TABLE readings_daily ON CLUSTER alveola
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
ENGINE = ReplicatedAggregatingMergeTree('/clickhouse/tables/{shard}/{database}/{table}', '{replica}')
PARTITION BY toYear(day)
ORDER BY (tenant_id, device_id, aqi_formula_version, day)
TTL day + toIntervalDay(retention_days) DELETE;

CREATE TABLE readings_daily_dist ON CLUSTER alveola AS readings_daily
ENGINE = Distributed(alveola, currentDatabase(), readings_daily, cityHash64(tenant_id));

-- Представления — над ЛОКАЛЬНЫМИ таблицами шарда: вставка в readings_dist
-- доходит до readings своего шарда, и агрегаты организации строятся там
-- же, где её показания (тот же ключ шардирования у *_dist).
CREATE MATERIALIZED VIEW readings_hourly_mv ON CLUSTER alveola TO readings_hourly AS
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

CREATE MATERIALIZED VIEW readings_daily_mv ON CLUSTER alveola TO readings_daily AS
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

INSERT INTO readings_dist SELECT * FROM clusterAllReplicas(alveola, currentDatabase(), readings_r1) FINAL
SETTINGS distributed_foreground_insert = 1;

DROP TABLE readings_r1 ON CLUSTER alveola SYNC;

-- +goose Down
-- Обратно к таблицам R1 на узле миграций: показания всех шардов
-- собираются в нереплицируемую readings этого узла, агрегаты строятся из
-- них заново представлениями R1 (0060501), реплицируемые таблицы
-- удаляются ON CLUSTER.
DROP VIEW IF EXISTS readings_daily_mv ON CLUSTER alveola;
DROP VIEW IF EXISTS readings_hourly_mv ON CLUSTER alveola;

CREATE TABLE readings_r1
(
    tenant_id           UUID,
    device_id           UUID,
    site_id             Nullable(UUID),
    room                LowCardinality(Nullable(String)),
    observed_at         DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)),
    measured_at         Nullable(DateTime64(3, 'UTC')) CODEC(DoubleDelta, ZSTD(1)),
    co2_ppm             Float32              CODEC(Gorilla, ZSTD(1)),
    temperature_c       Float32              CODEC(Gorilla, ZSTD(1)),
    humidity_pct        Float32              CODEC(Gorilla, ZSTD(1)),
    aqi                 UInt16               CODEC(T64, ZSTD(1)),
    aqi_dominant_metric Enum8('UNKNOWN' = 0, 'CO2_PPM' = 1, 'TEMPERATURE_C' = 2, 'HUMIDITY_PCT' = 3),
    aqi_formula_version UInt8,
    retention_days      UInt16,
    buffered            UInt8 DEFAULT 0
)
ENGINE = ReplacingMergeTree
PARTITION BY toYYYYMM(observed_at)
ORDER BY (tenant_id, device_id, observed_at)
TTL toDateTime(observed_at) + toIntervalDay(retention_days) DELETE
SETTINGS index_granularity = 8192, non_replicated_deduplication_window = 1000;

CREATE TABLE readings_hourly_r1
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

CREATE TABLE readings_daily_r1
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
PARTITION BY toYear(day)
ORDER BY (tenant_id, device_id, aqi_formula_version, day)
TTL day + toIntervalDay(retention_days) DELETE;

INSERT INTO readings_r1 SELECT * FROM readings_dist FINAL;

DROP TABLE readings_daily_dist ON CLUSTER alveola SYNC;
DROP TABLE readings_hourly_dist ON CLUSTER alveola SYNC;
DROP TABLE readings_dist ON CLUSTER alveola SYNC;
DROP TABLE readings_daily ON CLUSTER alveola SYNC;
DROP TABLE readings_hourly ON CLUSTER alveola SYNC;
DROP TABLE readings ON CLUSTER alveola SYNC;

RENAME TABLE readings_r1 TO readings, readings_hourly_r1 TO readings_hourly, readings_daily_r1 TO readings_daily;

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
