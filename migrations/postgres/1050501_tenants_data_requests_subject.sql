-- +goose NO TRANSACTION
-- +goose Up
-- R1.5.5 — заявки субъекта персональных данных (FR-48a, US-106) в той же
-- таблице tenants.data_requests: subject_user_id — пользователь, чьи
-- данные выгружаются или уничтожаются; NULL — заявка организации
-- (FR-46, FR-47). Заявка субъекта живёт в организации, в которой он
-- работает (токен несёт её), под той же политикой RLS; перечень заявок
-- организации заявок субъектов не показывает.
--
-- Одна исполняемая заявка вида — теперь на организацию и субъекта:
-- новый частичный уникальный индекс по (tenant_id, kind, subject_user_id)
-- с NULLS NOT DISTINCT (заявки организации по-прежнему не дублируются),
-- прежний удаляется. Индексы на таблице с данными — CONCURRENTLY, вне
-- транзакции (00-conventions.md, раздел 10.2); прерванное построение
-- убирается повторным запуском.
-- squawk-ignore-file ban-concurrent-index-creation-in-transaction

SET lock_timeout = '5s';
SET statement_timeout = '600s';

ALTER TABLE tenants.data_requests ADD COLUMN IF NOT EXISTS subject_user_id uuid;

DROP INDEX CONCURRENTLY IF EXISTS tenants.data_requests_active_subject_key;
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS data_requests_active_subject_key
    ON tenants.data_requests (tenant_id, kind, subject_user_id) NULLS NOT DISTINCT
    WHERE status IN ('PENDING', 'IN_PROGRESS');
DROP INDEX CONCURRENTLY IF EXISTS tenants.data_requests_active_key;

-- +goose Down
SET lock_timeout = '5s';
SET statement_timeout = '600s';
DROP INDEX CONCURRENTLY IF EXISTS tenants.data_requests_active_key;
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS data_requests_active_key ON tenants.data_requests (tenant_id, kind)
    WHERE status IN ('PENDING', 'IN_PROGRESS') AND subject_user_id IS NULL;
DROP INDEX CONCURRENTLY IF EXISTS tenants.data_requests_active_subject_key;
ALTER TABLE tenants.data_requests DROP COLUMN IF EXISTS subject_user_id;
