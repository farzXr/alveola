-- +goose NO TRANSACTION
-- +goose Up
-- R1.1.6 — поиск сертификата публикации по MD5 (авторизационный hook:
-- ISSUED → ACTIVE и подтверждение ротации) и прежних сертификатов,
-- ожидающих замещения (задание окна перекрытия).
--
-- Индексы на существующей таблице — CONCURRENTLY, без блокировки записи
-- на время построения, поэтому вне транзакции (goose NO TRANSACTION);
-- прерванное построение убирается повторным запуском: сначала DROP … IF
-- EXISTS (IF NOT EXISTS пропустил бы недостроенный индекс).

SET lock_timeout = '5s';
SET statement_timeout = '300s';

DROP INDEX CONCURRENTLY IF EXISTS devices.device_certificates_md5_idx;

-- squawk считает каждую миграцию транзакционной (assume_in_transaction в
-- .squawk.toml); эта выполняется вне транзакции (NO TRANSACTION выше).
-- squawk-ignore ban-concurrent-index-creation-in-transaction
CREATE INDEX CONCURRENTLY IF NOT EXISTS device_certificates_md5_idx
    ON devices.device_certificates (certificate_md5) WHERE certificate_md5 IS NOT NULL;

DROP INDEX CONCURRENTLY IF EXISTS devices.device_certificates_pending_idx;

-- squawk-ignore ban-concurrent-index-creation-in-transaction
CREATE INDEX CONCURRENTLY IF NOT EXISTS device_certificates_pending_idx
    ON devices.device_certificates (supersede_deadline) WHERE status = 'PENDING_SUPERSEDE';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS devices.device_certificates_pending_idx;
DROP INDEX CONCURRENTLY IF EXISTS devices.device_certificates_md5_idx;
