-- +goose Up
-- R0.8.1 — проверка внешнего ключа notification_deliveries.channel_id,
-- добавленного NOT VALID миграцией 0080103: отдельной транзакцией
-- (расширение — сжатие, 11-cicd-and-environments.md, раздел 3.1).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE notifications.notification_deliveries VALIDATE CONSTRAINT notification_deliveries_channel_id_fkey;

-- +goose Down
-- Проверка ограничения не меняет схему: откатывать нечего.
SELECT 1;
