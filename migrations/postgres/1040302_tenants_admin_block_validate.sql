-- +goose Up
-- R1.4.3 — проверка ограничений административной блокировки,
-- добавленных NOT VALID миграцией 1040301: отдельной транзакцией
-- (11-cicd-and-environments.md, раздел 3.1).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE tenants.tenants VALIDATE CONSTRAINT tenants_blocked_from_check;
ALTER TABLE tenants.tenants VALIDATE CONSTRAINT tenants_blocked_from_status_check;

-- +goose Down
-- Проверка ограничения не меняет схему: откатывать нечего.
SELECT 1;
