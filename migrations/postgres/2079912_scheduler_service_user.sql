-- +goose Up
-- R2.5.6 — пользователь базы планировщика по шаблону R2.5.1–R2.5.5: права
-- только на схему scheduler — очередь заданий river и журнал запусков.
--
-- alveola_svc_scheduler — группа прав на схему; членство alveola ведёт
-- `alveola migrate service-access` по services.scheduler.
--
-- Служебные роли — задания планировщика по всем схемам, как есть: И-12
-- (alveola_outbox_cleaner, очистка исходящих таблиц), И-13
-- (alveola_data_eraser: исходящие таблицы, очередь неразобранных и журнал
-- действий организации по заявке; таблицы модулей у неё отняли И-16, И-19,
-- И-21, И-25, И-26), И-15 (alveola_activity_cleaner).
--
-- platform.bus_deliveries — строки потребителей сервиса (префикс
-- scheduler.).
--
-- alveola_scheduler — пользователь входа. Пароль и LOGIN задают
-- bootstrap.sql (dev, тесты) и managed.roles CloudNativePG (кластер).
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_svc_scheduler') THEN
        CREATE ROLE alveola_svc_scheduler NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_scheduler') THEN
        CREATE ROLE alveola_scheduler NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO alveola_scheduler', current_database());
END
$$;
-- +goose StatementEnd

GRANT alveola_svc_scheduler TO alveola_scheduler WITH INHERIT TRUE, SET FALSE;
GRANT alveola_outbox_cleaner TO alveola_scheduler WITH INHERIT FALSE, SET TRUE;
GRANT alveola_data_eraser TO alveola_scheduler WITH INHERIT FALSE, SET TRUE;
GRANT alveola_activity_cleaner TO alveola_scheduler WITH INHERIT FALSE, SET TRUE;
GRANT alveola_dlq_writer TO alveola_scheduler WITH INHERIT FALSE, SET TRUE;
GRANT alveola_svc_scheduler TO alveola WITH INHERIT TRUE, SET FALSE;

GRANT USAGE ON SCHEMA scheduler, platform TO alveola_svc_scheduler;

-- Права, политики и функции рабочей роли переходят на группу перебором
-- каталога, как у R2.5.4–R2.5.5. Политика получает группу в дополнение к
-- своим ролям: у политик platform.tenant_keys уже есть группы прежних
-- сервисов.
-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_app' AND table_schema = 'scheduler'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON scheduler.%I TO alveola_svc_scheduler', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'scheduler' AND c.relkind = 'S' AND a.grantee = 'alveola_app'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE scheduler.%I TO alveola_svc_scheduler', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'scheduler'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_app'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_svc_scheduler', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_app', r.func);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname, roles
        FROM pg_policies
        WHERE 'alveola_app' = ANY (roles) AND schemaname = 'scheduler'
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO %s', r.policyname, r.schemaname, r.tablename,
            (SELECT string_agg(quote_ident(x), ', ') FROM unnest(array_append(r.roles, 'alveola_svc_scheduler'::name)) x));
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA scheduler FROM alveola_app;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA scheduler FROM alveola_app;
REVOKE USAGE ON SCHEMA scheduler FROM alveola_app;

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.bus_deliveries TO alveola_svc_scheduler;
CREATE POLICY bus_deliveries_scheduler ON platform.bus_deliveries TO alveola_svc_scheduler
    USING (consumer LIKE 'scheduler.%') WITH CHECK (consumer LIKE 'scheduler.%');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DROP POLICY bus_deliveries_scheduler ON platform.bus_deliveries;
REVOKE ALL ON platform.bus_deliveries FROM alveola_svc_scheduler;

GRANT USAGE ON SCHEMA scheduler TO alveola_app;
-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_svc_scheduler' AND table_schema = 'scheduler'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON scheduler.%I TO alveola_app', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'scheduler' AND c.relkind = 'S' AND a.grantee = 'alveola_svc_scheduler'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE scheduler.%I TO alveola_app', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'scheduler'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_svc_scheduler'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_app', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_svc_scheduler', r.func);
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA scheduler FROM alveola_svc_scheduler;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA scheduler FROM alveola_svc_scheduler;

-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT schemaname, tablename, policyname, roles
        FROM pg_policies
        WHERE 'alveola_svc_scheduler' = ANY (roles) AND policyname NOT LIKE 'bus_deliveries_%'
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO %s', r.policyname, r.schemaname, r.tablename,
            (SELECT string_agg(quote_ident(x), ', ') FROM unnest(array_remove(r.roles, 'alveola_svc_scheduler'::name)) x));
    END LOOP;
END
$$;
-- +goose StatementEnd
REVOKE USAGE ON SCHEMA scheduler, platform FROM alveola_svc_scheduler;

-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM alveola_scheduler', current_database());
END
$$;
-- +goose StatementEnd
-- Роли не удаляются: они общие для кластера (шаблон тестов, вторая база
-- dev).
REVOKE alveola_svc_scheduler FROM alveola;
REVOKE alveola_dlq_writer FROM alveola_scheduler;
REVOKE alveola_activity_cleaner FROM alveola_scheduler;
REVOKE alveola_data_eraser FROM alveola_scheduler;
REVOKE alveola_outbox_cleaner FROM alveola_scheduler;
REVOKE alveola_svc_scheduler FROM alveola_scheduler;
