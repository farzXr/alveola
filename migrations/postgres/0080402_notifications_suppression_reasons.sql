-- +goose Up
-- R0.8.4 — причины подавления «тревога подтверждена» и «тревога
-- закрыта»: незавершённая доставка тревоги, подтверждённой или закрытой
-- раньше отправки, отменяется и остаётся в журнале записью SUPPRESSED с
-- причиной (FR-29, US-602; 10d/12, suppressedRule: подавление
-- фиксируется записью, а не отсутствием записи). Контракт — OpenAPI
-- 1.3.14 (alertAcknowledged, alertResolved), notifications.proto
-- (SUPPRESSION_REASON_ALERT_ACKNOWLEDGED = 7, _ALERT_RESOLVED = 8).
--
-- Замена ограничения — NOT VALID (без проверки строк под блокировкой
-- изменения таблицы); проверка — миграцией 0080403.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE notifications.notification_deliveries DROP CONSTRAINT notification_deliveries_suppression_reason_check;
ALTER TABLE notifications.notification_deliveries ADD CONSTRAINT notification_deliveries_suppression_reason_check
    CHECK (suppression_reason IN (
        'DND_WINDOW', 'CHANNEL_NOT_VERIFIED', 'CHANNEL_REVOKED', 'PLAN_DOES_NOT_INCLUDE_CHANNEL',
        'QUOTA_EXCEEDED', 'OUT_OF_SCOPE', 'ALERT_ACKNOWLEDGED', 'ALERT_RESOLVED')) NOT VALID;

-- +goose Down
ALTER TABLE notifications.notification_deliveries DROP CONSTRAINT notification_deliveries_suppression_reason_check;
ALTER TABLE notifications.notification_deliveries ADD CONSTRAINT notification_deliveries_suppression_reason_check
    CHECK (suppression_reason IN (
        'DND_WINDOW', 'CHANNEL_NOT_VERIFIED', 'CHANNEL_REVOKED', 'PLAN_DOES_NOT_INCLUDE_CHANNEL',
        'QUOTA_EXCEEDED', 'OUT_OF_SCOPE'));
