-- +goose Up
-- R1.2.5 — проверка ограничения причины тревоги о потере связи,
-- добавленного NOT VALID миграцией 1020501: отдельной транзакцией
-- (11-cicd-and-environments.md, раздел 3.1).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE rules.alerts VALIDATE CONSTRAINT alerts_offline_reason_check;

-- +goose Down
-- Проверка ограничения не меняет схему: откатывать нечего.
SELECT 1;
