-- +goose Up
-- R0.3.6 — схема notifications: журнал доставки оповещений
-- notifications.notification_deliveries (06-data-contracts.md, разделы
-- 4.1, 4.1.1, 4.2; notifications.proto, DeliveryStatus, SuppressionReason;
-- C4 L4 10d/12-delivery-log-writer.puml).
--
-- Таблица создаётся сразу с полным набором колонок модели данных: задачи
-- этапа R0.8 (каналы, очередь доставки, журнал для пользователя)
-- добавляют поведение, а не колонки. Уже здесь она нужна как хранилище
-- идемпотентности потребителя alerts.events: «оповещение по паре
-- (alert_id, repeat_index) отправлено» — это строка журнала (06, раздел
-- 4.1.1, индексы: «Идемпотентность доставки; она же — проверка
-- „оповещение по тревоге отправлено“»).
--
-- CONTACT_CHANNELS и NOTIFICATION_PREFERENCES создаёт задача R0.8.1
-- вместе с шифрованием адресов; внешний ключ channel_id → contact_channels
-- добавляет она же отдельной миграцией (NOT VALID + VALIDATE) — ссылаться
-- сейчас не на что.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE SCHEMA notifications;
REVOKE ALL ON SCHEMA notifications FROM PUBLIC;
GRANT USAGE ON SCHEMA notifications TO alveola_app;

-- Запись журнала: одна попытка оповестить одного адресата по одному
-- каналу. Значения перечислений — alveola.common.v1.Channel и
-- alveola.notifications.v1.DeliveryStatus, SuppressionReason без
-- префикса.
CREATE TABLE notifications.notification_deliveries (
    delivery_id         uuid        PRIMARY KEY,
    tenant_id           uuid        NOT NULL,
    -- Снимок площадки тревоги: журнал фильтруется по площадке (FR-57,
    -- FR-58). Без внешнего ключа — схема другого владельца (06, 4.1.1).
    site_id             uuid,
    -- NULL — системное уведомление без тревоги (приглашение, неудачное
    -- списание; NotificationDelivery.alertId в OpenAPI).
    alert_id            uuid,
    -- Адресат-пользователь. NULL — адресат не пользователь платформы:
    -- приглашённый по адресу (FR-7) и адрес из конфигурации скелета
    -- (smtp.alert_recipient, R0.3.6–R0.8.3).
    user_id             uuid,
    -- Контактный канал; внешний ключ — R0.8.1 (см. шапку).
    channel_id          uuid,
    channel             text        NOT NULL,
    status              text        NOT NULL,
    suppression_reason  text,
    -- Адрес по маске: адрес целиком — персональные данные, в журнал не
    -- пишется (10d/12, MaskedAddress).
    address_masked      text        NOT NULL,
    provider_message_id text,
    failure_reason      text,
    -- squawk-ignore prefer-bigint-over-int
    attempt             integer     NOT NULL DEFAULT 0,
    -- 0 — первичное оповещение, >0 — напоминание (R0.7.4).
    -- squawk-ignore prefer-bigint-over-int
    repeat_index        integer     NOT NULL DEFAULT 0,
    sent_at             timestamptz,
    delivered_at        timestamptz,
    CONSTRAINT notification_deliveries_channel_check CHECK (channel IN ('EMAIL', 'PUSH', 'SMS')),
    CONSTRAINT notification_deliveries_status_check CHECK (status IN (
        'QUEUED', 'SENT', 'DELIVERED', 'FAILED', 'SUPPRESSED')),
    CONSTRAINT notification_deliveries_suppression_reason_check CHECK (suppression_reason IN (
        'DND_WINDOW', 'CHANNEL_NOT_VERIFIED', 'CHANNEL_REVOKED', 'PLAN_DOES_NOT_INCLUDE_CHANNEL',
        'QUOTA_EXCEEDED', 'OUT_OF_SCOPE')),
    -- Подавление фиксируется записью с причиной (10d/12, suppressedRule);
    -- причина без подавления бессмысленна.
    CONSTRAINT notification_deliveries_suppressed_check CHECK (
        (status = 'SUPPRESSED') = (suppression_reason IS NOT NULL)),
    -- Отправленное — с моментом отправки.
    CONSTRAINT notification_deliveries_sent_check CHECK (
        status NOT IN ('SENT', 'DELIVERED') OR sent_at IS NOT NULL),
    CONSTRAINT notification_deliveries_attempt_check CHECK (attempt >= 0),
    CONSTRAINT notification_deliveries_repeat_index_check CHECK (repeat_index >= 0)
);

-- Идемпотентность доставки и проверка «оповещение по тревоге
-- отправлено» (06, раздел 4.1.1, индексы). Индекс не уникальный: по одной
-- паре (тревога, номер повтора) адресатов и каналов несколько (R0.8).
CREATE INDEX notification_deliveries_alert_idx
    ON notifications.notification_deliveries (tenant_id, alert_id, repeat_index);
-- Журнал доставки организации, новые сверху (10d/12, deliveriesTable).
CREATE INDEX notification_deliveries_sent_idx
    ON notifications.notification_deliveries (tenant_id, sent_at DESC);

REVOKE ALL ON notifications.notification_deliveries FROM PUBLIC;
-- Журнал — данные организации без ограничений на UPDATE (10d/12):
-- статус записи меняется по мере доставки. Удаление — вместе с данными
-- организации (FR-47, R1).
GRANT SELECT, INSERT, UPDATE ON notifications.notification_deliveries TO alveola_app;

ALTER TABLE notifications.notification_deliveries ENABLE ROW LEVEL SECURITY;
ALTER TABLE notifications.notification_deliveries FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON notifications.notification_deliveries
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP TABLE notifications.notification_deliveries;
DROP SCHEMA notifications;
