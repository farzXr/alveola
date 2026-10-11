-- +goose NO TRANSACTION
-- +goose Up
-- R0.3.4 — таблица валидированных показаний (06-data-contracts.md, раздел
-- 4.4, уровень 1; C4 L4 10b/09-clickhouse-writer.puml).
--
-- Колонки, кодеки, партиционирование и ключ сортировки — целевые, как в
-- 06, раздел 4.4. Отличия одноузловой топологии R0–R1 (13a, раздел 13):
--   1. ReplacingMergeTree вместо ReplicatedReplacingMergeTree и без
--      ON CLUSTER: кластера ClickHouse нет до R2.1.3;
--   2. распределённой таблицы readings_dist нет — до шардирования она
--      ничего не распределяет; на R2 запросы переходят на неё;
--   3. non_replicated_deduplication_window: на нереплицируемом движке
--      insert_deduplication_token = event_id (06, раздел 3.0) работает
--      только с окном дедупликации, а у реплицируемого оно включено по
--      умолчанию (1000 последних вставок).
-- TTL по колонке retention_days и агрегаты (часовые, суточные) —
-- задача R0.6.5: колонка заведена здесь, чтобы каждая строка с первого
-- показания несла свой срок хранения (решение Р-7).
--
-- Таблица создаётся в базе подключения (ch.database, в dev и кластере —
-- telemetry): имя базы в DDL не пишется, потому что тесты получают
-- собственную базу (testkit.ClickHouse).
--
-- NO TRANSACTION: транзакций DDL в ClickHouse нет.
CREATE TABLE readings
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
SETTINGS index_granularity = 8192, non_replicated_deduplication_window = 1000;

-- +goose Down
DROP TABLE readings;
