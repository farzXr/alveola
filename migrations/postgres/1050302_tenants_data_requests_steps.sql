-- +goose Up
-- R1.5.3 — состояние шагов саги удаления данных организации в заявке
-- (FR-47, FR-48: «состояние каждого шага наблюдаемо»; tenant.proto,
-- DataRequest.steps — DeletionStep; C4 L4 10k/07, SagaState).
--
-- Расширение существующей таблицы (00-conventions.md, раздел 10.2):
-- колонка с постоянным значением по умолчанию добавляется без
-- переписывания таблицы (PostgreSQL 11+), прежний код её не читает.
-- Шаги — массив JSON по шагу саги ({owner, status, attempts,
-- completed_at, failure_reason}): их порядок и состав задаёт
-- исполнитель (Scheduler), владелец записи их хранит и отдаёт клиенту.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE tenants.data_requests ADD COLUMN steps jsonb NOT NULL DEFAULT '[]'::jsonb;

-- +goose Down
ALTER TABLE tenants.data_requests DROP COLUMN steps;
