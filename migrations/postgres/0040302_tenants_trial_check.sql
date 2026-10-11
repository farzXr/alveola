-- +goose Up
-- R0.4.3 — проверка ограничения tenants_trial_ends_check, добавленного
-- NOT VALID миграцией 0040301: отдельной транзакцией, чтобы проверка
-- строк не держала блокировку, взятую изменением таблицы (расширение —
-- сжатие, 11-cicd-and-environments.md, раздел 3.1).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE tenants.tenants VALIDATE CONSTRAINT tenants_trial_ends_check;

-- +goose Down
-- Проверка ограничения не меняет схему: откатывать нечего.
SELECT 1;
