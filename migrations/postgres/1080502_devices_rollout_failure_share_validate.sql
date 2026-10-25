-- +goose Up
-- R1.8.5 — проверка ограничения порога доли отказов, добавленного NOT
-- VALID миграцией 1080501: отдельной транзакцией
-- (11-cicd-and-environments.md, раздел 3.1).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE devices.firmware_rollouts VALIDATE CONSTRAINT firmware_rollouts_max_failure_percent_check;

-- +goose Down
-- Проверка ограничения не меняет схему: откатывать нечего.
SELECT 1;
