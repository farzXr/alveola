-- +goose Up
-- R2.5.1 — свой пользователь базы сервиса Notifications (G1-43): права
-- только на схему notifications, RLS та же, что у рабочей роли
-- (00-conventions.md, раздел 10.1).
--
-- Номер не выводится из идентификатора задачи: миграции R2.7 применены
-- раньше, а goose отвергает версию меньше применённой
-- (00-conventions.md, раздел 10.2).
--
-- alveola_svc_notifications — групповая роль прав сервиса. Права и политики
-- копируются с alveola_app перебором каталога: перечень здесь разошёлся бы
-- с таблицами river и таблицами следующих задач. Новая таблица схемы
-- получает права вместе с alveola_app; сверку делает
-- TestStep13_ServiceUserMirrorsSchema.
--
-- platform.tenant_keys — единственное исключение из «только своя схема»:
-- ключи организаций общие, и без них адрес канала не расшифровать. Права
-- те же, что у рабочей роли (SELECT, INSERT), под той же политикой.
--
-- alveola_notifications_eraser — строка И-16: удаление данных организации
-- в своей схеме. Общая роль И-13 охватывает все схемы, и выдать её сервису
-- значило бы вернуть ему чужие таблицы.
--
-- alveola_notifications — пользователь входа. Пароль и атрибут LOGIN
-- задают bootstrap.sql (dev, тесты) и managed.roles CloudNativePG
-- (кластер); здесь роль создаётся условно: членство должно выдаваться и на
-- базе, поднятой до этой миграции.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_svc_notifications') THEN
        CREATE ROLE alveola_svc_notifications NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_notifications_eraser') THEN
        CREATE ROLE alveola_notifications_eraser NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_notifications') THEN
        CREATE ROLE alveola_notifications NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO alveola_notifications', current_database());
END
$$;
-- +goose StatementEnd

GRANT alveola_svc_notifications TO alveola_notifications WITH INHERIT TRUE, SET FALSE;
GRANT alveola_notifications_eraser TO alveola_notifications WITH INHERIT FALSE, SET TRUE;
GRANT alveola_notifications_eraser TO alveola WITH INHERIT FALSE, SET TRUE;

GRANT USAGE ON SCHEMA notifications, platform TO alveola_svc_notifications;
GRANT SELECT, INSERT ON platform.tenant_keys TO alveola_svc_notifications;

-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_app' AND table_schema = 'notifications'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON notifications.%I TO alveola_svc_notifications', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'notifications' AND c.relkind = 'S' AND a.grantee = 'alveola_app'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE notifications.%I TO alveola_svc_notifications', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname
        FROM pg_policies
        WHERE 'alveola_app' = ANY (roles)
          AND (schemaname = 'notifications' OR (schemaname = 'platform' AND tablename = 'tenant_keys'))
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO alveola_app, alveola_svc_notifications',
            r.policyname, r.schemaname, r.tablename);
    END LOOP;
END
$$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA notifications TO alveola_notifications_eraser;

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['notification_deliveries', 'alert_progress', 'contact_channels',
                             'notification_preferences', 'push_policies'] LOOP
        EXECUTE format('GRANT SELECT (tenant_id), DELETE ON notifications.%I TO alveola_notifications_eraser', t);
        EXECUTE format($f$CREATE POLICY notifications_eraser_read ON notifications.%I FOR SELECT TO alveola_notifications_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
        EXECUTE format($f$CREATE POLICY notifications_eraser_delete ON notifications.%I FOR DELETE TO alveola_notifications_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    END LOOP;
END
$$;
-- +goose StatementEnd

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
DECLARE
    r record;
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['notification_deliveries', 'alert_progress', 'contact_channels',
                             'notification_preferences', 'push_policies'] LOOP
        EXECUTE format('DROP POLICY notifications_eraser_delete ON notifications.%I', t);
        EXECUTE format('DROP POLICY notifications_eraser_read ON notifications.%I', t);
        EXECUTE format('REVOKE ALL ON notifications.%I FROM alveola_notifications_eraser', t);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname
        FROM pg_policies
        WHERE 'alveola_svc_notifications' = ANY (roles)
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO alveola_app', r.policyname, r.schemaname, r.tablename);
    END LOOP;
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM alveola_notifications', current_database());
END
$$;
-- +goose StatementEnd

REVOKE USAGE ON SCHEMA notifications FROM alveola_notifications_eraser;
REVOKE ALL ON ALL TABLES IN SCHEMA notifications FROM alveola_svc_notifications;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA notifications FROM alveola_svc_notifications;
REVOKE ALL ON platform.tenant_keys FROM alveola_svc_notifications;
REVOKE USAGE ON SCHEMA notifications, platform FROM alveola_svc_notifications;
-- Роли не удаляются: они общие для кластера, и на них ссылаются другие
-- базы (шаблон тестов, вторая база dev).
REVOKE alveola_notifications_eraser FROM alveola;
REVOKE alveola_notifications_eraser FROM alveola_notifications;
REVOKE alveola_svc_notifications FROM alveola_notifications;
