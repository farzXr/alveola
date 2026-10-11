-- +goose NO TRANSACTION
-- +goose Up
-- R1.5.1 — частичный индекс по моменту публикации у существующих
-- исходящих таблиц: выборка пакета очистки «опубликованные раньше срока»
-- (app/cleanup, 1050103_platform_outbox_cleaner.sql) идёт по нему, а не
-- сканированием таблицы с миллионами записей (ingestion.outbox — запись на
-- каждое показание). Новые исходящие таблицы получают тот же индекс от
-- platform.create_outbox.
--
-- Индексы на существующих таблицах с данными — CONCURRENTLY, без
-- блокировки записи на время построения, поэтому вне транзакции (goose NO
-- TRANSACTION; 00-conventions.md, раздел 10.2); прерванное построение
-- убирается повторным запуском: сначала DROP … IF EXISTS (IF NOT EXISTS
-- пропустил бы недостроенный индекс).
-- squawk-ignore-file ban-concurrent-index-creation-in-transaction

SET lock_timeout = '5s';
SET statement_timeout = '600s';

DROP INDEX CONCURRENTLY IF EXISTS tenants.outbox_published_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS outbox_published_idx
    ON tenants.outbox (published_at) WHERE published_at IS NOT NULL;

DROP INDEX CONCURRENTLY IF EXISTS devices.outbox_published_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS outbox_published_idx
    ON devices.outbox (published_at) WHERE published_at IS NOT NULL;

DROP INDEX CONCURRENTLY IF EXISTS rules.outbox_published_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS outbox_published_idx
    ON rules.outbox (published_at) WHERE published_at IS NOT NULL;

DROP INDEX CONCURRENTLY IF EXISTS ingestion.outbox_published_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS outbox_published_idx
    ON ingestion.outbox (published_at) WHERE published_at IS NOT NULL;

DROP INDEX CONCURRENTLY IF EXISTS runtime.outbox_published_idx;
CREATE INDEX CONCURRENTLY IF NOT EXISTS outbox_published_idx
    ON runtime.outbox (published_at) WHERE published_at IS NOT NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS runtime.outbox_published_idx;
DROP INDEX CONCURRENTLY IF EXISTS ingestion.outbox_published_idx;
DROP INDEX CONCURRENTLY IF EXISTS rules.outbox_published_idx;
DROP INDEX CONCURRENTLY IF EXISTS devices.outbox_published_idx;
DROP INDEX CONCURRENTLY IF EXISTS tenants.outbox_published_idx;
