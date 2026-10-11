-- +goose Up
-- R0.2.4 — групповые роли базы (00-conventions.md, раздел 10.1;
-- tenant-isolation.md, раздел 5).
--
-- alveola_app — рабочая роль приложения: права на таблицы выдаются ей, и
-- политика tenant_isolation каждой таблицы написана для неё (TO alveola_app).
-- Остальные — служебные роли реестра служебных доступов И-1…И-9 и роль
-- записи журнала аудита (R0.2.7). Ни одна не имеет BYPASSRLS и LOGIN:
-- войти под ними нельзя, ими можно только стать через SET ROLE.
--
-- Роли общие для всего кластера, а не для базы, поэтому создаются
-- условно: повторное применение к другой базе того же кластера (шаблон
-- testkit, вторая база dev) не падает на существующей роли.

-- +goose StatementBegin
DO $$
DECLARE
    r text;
BEGIN
    FOREACH r IN ARRAY ARRAY[
        'alveola_app',
        'alveola_binder',              -- И-1: привязка устройства
        'alveola_platform_admin',      -- И-2: отвязка и перепривязка
        'alveola_outbox_publisher',    -- И-3: публикация outbox
        'alveola_validator',           -- И-4: ValidateDevice
        'alveola_invitation_reader',   -- И-5: приём приглашения
        'alveola_tenant_scanner',      -- И-6: задания по всем организациям
        'alveola_dlq_writer',          -- И-7: запись в platform.failed_messages
        'alveola_liveness_seeder',     -- И-8: засев индекса живости
        'alveola_audit_reader',        -- И-9: чтение журнала аудита
        'alveola_audit_writer'         -- только INSERT в audit.audit_log
    ] LOOP
        IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = r) THEN
            EXECUTE format(
                'CREATE ROLE %I NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
                'NOREPLICATION NOBYPASSRLS', r);
        END IF;
    END LOOP;
END
$$;
-- +goose StatementEnd

-- Рабочая роль — с наследованием: её права и политики действуют на
-- каждом запросе пользователя alveola без переключения.
GRANT alveola_app TO alveola WITH INHERIT TRUE;

-- Служебные роли — БЕЗ наследования, но с правом SET ROLE (PostgreSQL
-- 16+). InSystemTx переключается на роль командой SET LOCAL ROLE внутри
-- транзакции. Если бы роли наследовались, их разрешительные политики
-- (USING (tenant_id IS NULL) у alveola_binder, USING (true) у
-- alveola_validator) объединялись бы через OR с tenant_isolation на
-- каждом запросе приложения, и рабочая роль видела бы чужие строки.
GRANT alveola_binder            TO alveola WITH INHERIT FALSE, SET TRUE;
GRANT alveola_platform_admin    TO alveola WITH INHERIT FALSE, SET TRUE;
GRANT alveola_outbox_publisher  TO alveola WITH INHERIT FALSE, SET TRUE;
GRANT alveola_validator         TO alveola WITH INHERIT FALSE, SET TRUE;
GRANT alveola_invitation_reader TO alveola WITH INHERIT FALSE, SET TRUE;
GRANT alveola_tenant_scanner    TO alveola WITH INHERIT FALSE, SET TRUE;
GRANT alveola_dlq_writer        TO alveola WITH INHERIT FALSE, SET TRUE;
GRANT alveola_liveness_seeder   TO alveola WITH INHERIT FALSE, SET TRUE;
GRANT alveola_audit_reader      TO alveola WITH INHERIT FALSE, SET TRUE;
GRANT alveola_audit_writer      TO alveola WITH INHERIT FALSE, SET TRUE;

-- +goose Down
-- Роли удаляются, только если на них не ссылаются объекты других баз
-- кластера; иначе откат завершится ошибкой — это правильно: роль
-- используется.
REVOKE alveola_app, alveola_binder, alveola_platform_admin,
       alveola_outbox_publisher, alveola_validator, alveola_invitation_reader,
       alveola_tenant_scanner, alveola_dlq_writer, alveola_liveness_seeder,
       alveola_audit_reader, alveola_audit_writer
    FROM alveola;
DROP ROLE IF EXISTS alveola_app, alveola_binder, alveola_platform_admin,
       alveola_outbox_publisher, alveola_validator, alveola_invitation_reader,
       alveola_tenant_scanner, alveola_dlq_writer, alveola_liveness_seeder,
       alveola_audit_reader, alveola_audit_writer;
