-- +goose Up
-- R0.8.1 — внешний ключ записи журнала доставки на контактный канал
-- (06-data-contracts.md, раздел 4.1: CONTACT_CHANNELS ||--o{
-- NOTIFICATION_DELIVERIES; колонка channel_id создана R0.3.6 без ключа —
-- ссылаться было не на что).
--
-- Ключ добавляется NOT VALID — без проверки существующих строк под
-- блокировкой изменения таблицы; проверка — миграцией 0080104 отдельной
-- транзакцией (расширение — сжатие, 11-cicd-and-environments.md, раздел
-- 3.1). У записей до R0.8.1 channel_id пуст: канала у адреса из
-- конфигурации скелета нет.
--
-- ON DELETE не задан (NO ACTION): канал не удаляется, а отзывается, и
-- журнал обязан сохранять, через какой канал ушло оповещение (06, раздел
-- 4.1: «channel_id его не заменяет … журнал доставки обязан сохранять,
-- кому ушло оповещение»).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE notifications.notification_deliveries
    ADD CONSTRAINT notification_deliveries_channel_id_fkey
    FOREIGN KEY (channel_id) REFERENCES notifications.contact_channels (channel_id) NOT VALID;

-- +goose Down
ALTER TABLE notifications.notification_deliveries DROP CONSTRAINT notification_deliveries_channel_id_fkey;
