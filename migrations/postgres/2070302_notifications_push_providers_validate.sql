-- +goose Up
-- R2.7.3 — проверка ограничений снимка провайдера push, добавленных NOT
-- VALID миграцией 2070301: отдельной транзакцией
-- (11-cicd-and-environments.md, раздел 3.1).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE notifications.notification_deliveries VALIDATE CONSTRAINT notification_deliveries_push_provider_check;
ALTER TABLE notifications.notification_deliveries VALIDATE CONSTRAINT notification_deliveries_push_provider_channel_check;

-- +goose Down
-- Проверка ограничений не меняет схему: откатывать нечего.
SELECT 1;
