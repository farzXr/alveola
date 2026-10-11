-- +goose Up
-- R1.6.1 — проверка ограничения ручного закрытия тревоги, добавленного
-- NOT VALID миграцией 1060101: отдельной транзакцией
-- (11-cicd-and-environments.md, раздел 3.1).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE rules.alerts VALIDATE CONSTRAINT alerts_manual_resolution_check;

-- +goose Down
-- Проверка ограничения не меняет схему: откатывать нечего.
SELECT 1;
