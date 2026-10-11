-- +goose Up
-- R1.6.4 — предпочтения оповещений пользователя
-- notifications.notification_preferences (FR-28, FR-30, FR-30a; US-604;
-- 06-data-contracts.md, раздел 4.1, NOTIFICATION_PREFERENCES; C4 L4
-- 10d/03-preference-dnd-evaluator.puml): включённые каналы, окно «Не
-- беспокоить» в местном времени с часовым поясом и канал доставки
-- критического оповещения в окне тишины.
--
-- Строки нет — действуют значения по умолчанию (все каналы, окна нет,
-- критические — почтой): пользователь, ни разу не открывавший настройки,
-- получает оповещения так же, как до задачи. Ключ — (tenant_id, user_id),
-- а не user_id ER-модели: строка живёт в организации участника под RLS,
-- и ключ без организации давал бы при вставке в другой организации
-- нарушение уникальности по строке, которую политика скрывает (сигнал о
-- чужих данных).
--
-- Новая таблица (не изменение существующей): RLS ENABLE + FORCE и
-- политика рабочей роли (00-conventions.md, раздел 10.1); удаление данных
-- организации — ролью alveola_data_eraser (И-13, R1.5.3), как у остальных
-- таблиц схемы.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE notifications.notification_preferences (
    tenant_id                   uuid        NOT NULL,
    -- Пользователь платформы (tenants.users); без внешнего ключа — схема
    -- другого владельца (06, раздел 4.1).
    user_id                     uuid        NOT NULL,
    -- Включённые каналы: массив alveola.common.v1.Channel без префикса.
    enabled_channels            jsonb       NOT NULL,
    -- Окно «Не беспокоить»: местное время в часовом поясе dnd_timezone
    -- (идентификатор IANA); все три заданы либо не задано ни одно.
    dnd_from                    time,
    dnd_to                      time,
    dnd_timezone                text,
    critical_channel_during_dnd text        NOT NULL DEFAULT 'EMAIL',
    updated_at                  timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, user_id),
    CONSTRAINT notification_preferences_channels_check CHECK (jsonb_typeof(enabled_channels) = 'array'),
    CONSTRAINT notification_preferences_dnd_check CHECK (
        (dnd_from IS NULL) = (dnd_to IS NULL) AND (dnd_from IS NULL) = (dnd_timezone IS NULL)),
    CONSTRAINT notification_preferences_dnd_window_check CHECK (dnd_from IS DISTINCT FROM dnd_to OR dnd_from IS NULL),
    CONSTRAINT notification_preferences_critical_channel_check CHECK (
        critical_channel_during_dnd IN ('EMAIL', 'PUSH', 'SMS'))
);

REVOKE ALL ON notifications.notification_preferences FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON notifications.notification_preferences TO alveola_app;

ALTER TABLE notifications.notification_preferences ENABLE ROW LEVEL SECURITY;
ALTER TABLE notifications.notification_preferences FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON notifications.notification_preferences
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- И-13 tenant-isolation.md: удаление строк организации сагой удаления
-- данных (R1.5.3) — та же пара политик, что у остальных таблиц схемы.
GRANT SELECT (tenant_id), DELETE ON notifications.notification_preferences TO alveola_data_eraser;
CREATE POLICY eraser_read ON notifications.notification_preferences FOR SELECT TO alveola_data_eraser
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY eraser_delete ON notifications.notification_preferences FOR DELETE TO alveola_data_eraser
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP TABLE notifications.notification_preferences;
