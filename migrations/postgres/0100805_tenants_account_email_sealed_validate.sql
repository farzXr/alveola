-- +goose Up
-- R0.10.8 — проверка ограничений шифротекста адреса, добавленных NOT
-- VALID миграцией 0100804: отдельной транзакцией (расширение — сжатие,
-- 11-cicd-and-environments.md, раздел 3.1).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE tenants.users VALIDATE CONSTRAINT users_email_sealed_check;
ALTER TABLE tenants.invitations VALIDATE CONSTRAINT invitations_email_sealed_check;

-- +goose Down
-- Проверка ограничения не меняет схему: откатывать нечего.
SELECT 1;
