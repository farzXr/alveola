-- +goose Up
-- R0.8.4 — проверка ограничения причин подавления, заменённого NOT VALID
-- миграцией 0080402: отдельной транзакцией (расширение — сжатие,
-- 11-cicd-and-environments.md, раздел 3.1).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE notifications.notification_deliveries VALIDATE CONSTRAINT notification_deliveries_suppression_reason_check;

-- +goose Down
-- Проверка ограничения не меняет схему: откатывать нечего.
SELECT 1;
