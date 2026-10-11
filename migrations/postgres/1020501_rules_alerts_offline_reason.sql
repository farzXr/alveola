-- +goose Up
-- R1.2.5 — причина тревоги о потере связи rules.alerts.offline_reason
-- (FR-23, FR-19b; 10h/04, cleanDisconnectRule): HEARTBEAT_TIMEOUT —
-- признака живости нет дольше порога; NOT_RETURNED_AFTER_MAINTENANCE —
-- устройство отключилось штатно (перезагрузка, обновление прошивки) и не
-- вернулось к сроку. Причина — снимок события, на котором тревога создана,
-- как метрика и порог тревоги по правилу: оповещение и журнал показывают
-- её, не спрашивая Device Runtime.
--
-- Расширение существующей таблицы (00-conventions.md, раздел 10.2):
-- колонка без NOT NULL и без значения по умолчанию (у тревог по правилу и
-- у тревог до R1.2.5 её нет); ограничение — NOT VALID, проверка —
-- миграцией 1020502.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE rules.alerts ADD COLUMN offline_reason text;
ALTER TABLE rules.alerts ADD CONSTRAINT alerts_offline_reason_check
    CHECK (offline_reason IN ('HEARTBEAT_TIMEOUT', 'NOT_RETURNED_AFTER_MAINTENANCE')) NOT VALID;

-- +goose Down
ALTER TABLE rules.alerts DROP CONSTRAINT alerts_offline_reason_check;
ALTER TABLE rules.alerts DROP COLUMN offline_reason;
