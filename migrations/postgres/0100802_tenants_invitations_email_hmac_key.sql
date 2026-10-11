-- +goose NO TRANSACTION
-- +goose Up
-- R0.10.8 — уникальность действующего приглашения на адрес по
-- имитовставке адреса (FR-28c): прежний индекс
-- invitations_pending_email_key строился по открытому адресу
-- (lower(email)) и удаляется вместе с колонкой миграцией 0100804.
--
-- Индекс на существующей таблице создаётся CONCURRENTLY — без блокировки
-- записи на время построения, поэтому миграция выполняется вне
-- транзакции (goose NO TRANSACTION), а прерванное построение убирается
-- повторным запуском: IF NOT EXISTS пропустил бы недостроенный
-- (INVALID) индекс, поэтому сначала — DROP … IF EXISTS.

SET lock_timeout = '5s';
SET statement_timeout = '300s';

DROP INDEX CONCURRENTLY IF EXISTS tenants.invitations_pending_email_hmac_key;

-- squawk считает каждую миграцию транзакционной (assume_in_transaction в
-- .squawk.toml — так goose выполняет миграции по умолчанию); эта
-- выполняется вне транзакции (NO TRANSACTION выше).
-- squawk-ignore ban-concurrent-index-creation-in-transaction
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS invitations_pending_email_hmac_key
    ON tenants.invitations (tenant_id, email_hmac) WHERE status = 'PENDING';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS tenants.invitations_pending_email_hmac_key;
