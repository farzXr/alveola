-- +goose NO TRANSACTION
-- +goose Up
-- R1.4.4 — отказы обработки показаний устройства по ключу сообщения
-- (у сообщений конвейера приёма ключ — идентификатор устройства, у
-- событий шины — «организация:устройство») для консоли поддержки.
--
-- Индекс на существующей таблице — CONCURRENTLY, вне транзакции (goose
-- NO TRANSACTION); прерванное построение убирается повторным запуском:
-- сначала DROP … IF EXISTS.

SET lock_timeout = '5s';
SET statement_timeout = '300s';

DROP INDEX CONCURRENTLY IF EXISTS platform.failed_messages_key_idx;

-- squawk считает каждую миграцию транзакционной (assume_in_transaction в
-- .squawk.toml); эта выполняется вне транзакции (NO TRANSACTION выше).
-- squawk-ignore ban-concurrent-index-creation-in-transaction
CREATE INDEX CONCURRENTLY IF NOT EXISTS failed_messages_key_idx
    ON platform.failed_messages (original_key, failed_at) WHERE original_key IS NOT NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS platform.failed_messages_key_idx;
