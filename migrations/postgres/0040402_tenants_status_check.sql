-- +goose Up
-- R0.4.4 — проверка ограничений статуса организации, добавленных NOT
-- VALID миграцией 0040401: отдельной транзакцией (расширение — сжатие,
-- 11-cicd-and-environments.md, раздел 3.1).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE tenants.tenants VALIDATE CONSTRAINT tenants_status_check;
ALTER TABLE devices.devices VALIDATE CONSTRAINT devices_tenant_status_check;

-- +goose Down
-- Проверка ограничений не меняет схему: откатывать нечего.
SELECT 1;
