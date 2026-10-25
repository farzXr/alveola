-- +goose Up
-- R2.7.3 — мультипровайдерный push (FR-27a, US-606, NFR-COMPL-2) и
-- выключатель push организации (EN-R2.7c; 08-threat-model-and-data-protection.md,
-- раздел 5.7, мера 3; 06-data-contracts.md, раздел 4.1).
--
-- 1. notification_deliveries.push_provider — снимок провайдера push на
--    момент постановки записи (сверка R0.10.6, G2-36): у пользователя
--    теперь бывает несколько push-каналов разных провайдеров, при отказе
--    выбранного доставка переключается на следующий (10d/05,
--    fallbackRule), и журнал обязан показывать, через какого провайдера
--    ушло оповещение, даже когда канал позже отозван. Расширение
--    существующей таблицы (00-conventions.md, раздел 10.2): колонка без
--    NOT NULL и значения по умолчанию, ограничения — NOT VALID, проверка —
--    миграцией 2070302. Прежние записи не переносятся: под FORCE ROW
--    LEVEL SECURITY владелец таблицы строк организаций не видит, а до
--    R2.7.3 провайдер был один (WEBPUSH) — NULL у push-записи означает
--    «до снимка провайдера». Ограничение «провайдер только у push» не
--    требует провайдера у push: версия R2.7.2 в окне сине-зелёного выката
--    пишет push-записи без колонки.
--
-- 2. notifications.push_policies — настройка push организации: включил
--    ли владелец push и какую версию предупреждения владельцу
--    (обязанности оператора по ст. 12 152-ФЗ) он принял. Строки нет —
--    владелец ещё не решал: push разрешён, только если в организации уже
--    есть действующие push-каналы (подписки R0.8.6 до появления
--    выключателя), — это правило приложения, а не перенос данных (см.
--    пункт 1 о FORCE ROW LEVEL SECURITY). Новая таблица организации: RLS
--    ENABLE + FORCE и политика рабочей роли (00-conventions.md, раздел
--    10.1); удаление по заявке — ролью alveola_data_eraser (И-13).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE notifications.notification_deliveries ADD COLUMN push_provider text;
ALTER TABLE notifications.notification_deliveries ADD CONSTRAINT notification_deliveries_push_provider_check
    CHECK (push_provider IN ('APNS', 'FCM', 'RUSTORE', 'HMS', 'WEBPUSH')) NOT VALID;
ALTER TABLE notifications.notification_deliveries ADD CONSTRAINT notification_deliveries_push_provider_channel_check
    CHECK (push_provider IS NULL OR channel = 'PUSH') NOT VALID;

CREATE TABLE notifications.push_policies (
    -- Ссылка на tenants.tenants — без внешнего ключа: схема другого
    -- владельца (06, раздел 4.1). Строка — одна на организацию.
    tenant_id            uuid        PRIMARY KEY,
    enabled              boolean     NOT NULL,
    -- Версия предупреждения владельцу (port.OwnerPushNoticeVersion),
    -- принятого при последнем включении; у выключенного — версия,
    -- принятая прежде, либо NULL, если push ни разу не включался.
    owner_notice_version text,
    -- Владелец, изменивший настройку последним (tenants.users).
    changed_by_user_id   uuid        NOT NULL,
    changed_at           timestamptz NOT NULL,
    -- Включённый push — только с принятым предупреждением.
    CONSTRAINT push_policies_notice_check CHECK (NOT enabled OR owner_notice_version IS NOT NULL)
);

REVOKE ALL ON notifications.push_policies FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON notifications.push_policies TO alveola_app;

ALTER TABLE notifications.push_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE notifications.push_policies FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON notifications.push_policies
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- И-13 tenant-isolation.md: удаление строки организации сагой удаления
-- данных (R1.5.3) — та же пара политик, что у остальных таблиц схемы.
GRANT SELECT (tenant_id), DELETE ON notifications.push_policies TO alveola_data_eraser;
CREATE POLICY eraser_read ON notifications.push_policies FOR SELECT TO alveola_data_eraser
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY eraser_delete ON notifications.push_policies FOR DELETE TO alveola_data_eraser
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP TABLE notifications.push_policies;
ALTER TABLE notifications.notification_deliveries DROP CONSTRAINT notification_deliveries_push_provider_channel_check;
ALTER TABLE notifications.notification_deliveries DROP CONSTRAINT notification_deliveries_push_provider_check;
ALTER TABLE notifications.notification_deliveries DROP COLUMN push_provider;
