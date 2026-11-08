-- +goose Up
-- R2.5.4 — пользователь базы сервиса Device Runtime по шаблону R2.5.1–R2.5.3
-- (00-conventions.md, раздел 10.1): права только на схему runtime — команды
-- устройствам и исходящая таблица runtime.outbox. Состояние связи и индекс
-- присутствия — в Redis.
--
-- alveola_svc_runtime — группа прав на схему; отзыв и возврат членства
-- alveola ведёт `alveola migrate service-access` по services.device_runtime.
--
-- alveola_runtime_publisher — строка И-20 (публикатор runtime.outbox),
-- alveola_runtime_eraser — строка И-21 (удаление команд организации), по
-- той же причине, что И-18 и И-19.
--
-- alveola_liveness_seeder (И-8) — засев индекса обхода из реестра
-- устройств и отметок недоставленных команд: сервису выдаётся только
-- SET ROLE, как монолиту. Чтение devices.devices этой ролью остаётся
-- межконтекстным, пока Device Identity не выделен (R2.5.5).
--
-- platform.bus_deliveries — строки потребителей сервиса (префикс runtime.).
--
-- alveola_runtime — пользователь входа. Пароль и LOGIN задают bootstrap.sql
-- (dev, тесты) и managed.roles CloudNativePG (кластер).
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_svc_runtime') THEN
        CREATE ROLE alveola_svc_runtime NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_runtime_publisher') THEN
        CREATE ROLE alveola_runtime_publisher NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_runtime_eraser') THEN
        CREATE ROLE alveola_runtime_eraser NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_runtime') THEN
        CREATE ROLE alveola_runtime NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO alveola_runtime', current_database());
END
$$;
-- +goose StatementEnd

GRANT alveola_svc_runtime TO alveola_runtime WITH INHERIT TRUE, SET FALSE;
GRANT alveola_runtime_publisher TO alveola_runtime WITH INHERIT FALSE, SET TRUE;
GRANT alveola_runtime_eraser TO alveola_runtime WITH INHERIT FALSE, SET TRUE;
GRANT alveola_dlq_writer TO alveola_runtime WITH INHERIT FALSE, SET TRUE;
GRANT alveola_liveness_seeder TO alveola_runtime WITH INHERIT FALSE, SET TRUE;
GRANT alveola_svc_runtime TO alveola WITH INHERIT TRUE, SET FALSE;
GRANT alveola_runtime_eraser TO alveola WITH INHERIT FALSE, SET TRUE;
-- Монолиту роль публикатора не нужна (у него И-3), но реестр проверяется
-- от его имени, как у И-17.
GRANT alveola_runtime_publisher TO alveola WITH INHERIT FALSE, SET TRUE;

GRANT USAGE ON SCHEMA runtime, platform TO alveola_svc_runtime;

-- Права, политики и функции рабочей роли переходят на группу перебором
-- каталога: перечень разошёлся бы с таблицами river и следующих задач.
-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_app' AND table_schema = 'runtime'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON runtime.%I TO alveola_svc_runtime', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'runtime' AND c.relkind = 'S' AND a.grantee = 'alveola_app'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE runtime.%I TO alveola_svc_runtime', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'runtime'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_app'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_svc_runtime', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_app', r.func);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname
        FROM pg_policies
        WHERE 'alveola_app' = ANY (roles) AND schemaname = 'runtime'
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO alveola_app, alveola_svc_runtime',
            r.policyname, r.schemaname, r.tablename);
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA runtime FROM alveola_app;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA runtime FROM alveola_app;
REVOKE USAGE ON SCHEMA runtime FROM alveola_app;

-- Публикатор шины сервиса: те же политики, что у И-3.
GRANT USAGE ON SCHEMA runtime TO alveola_runtime_publisher;
GRANT SELECT, UPDATE (published_at, locked_until, attempts, last_error) ON runtime.outbox TO alveola_runtime_publisher;
ALTER POLICY publisher_read ON runtime.outbox TO alveola_outbox_publisher, alveola_runtime_publisher;
ALTER POLICY publisher_lease ON runtime.outbox TO alveola_outbox_publisher, alveola_runtime_publisher;

-- Удаление данных организации: таблицы модуля переходят от И-13 к своей
-- роли (исходящая таблица остаётся у И-13 и И-12 — это задания
-- планировщика по всем исходящим таблицам).
GRANT USAGE ON SCHEMA runtime TO alveola_runtime_eraser;
-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['device_commands'] LOOP
        EXECUTE format('DROP POLICY eraser_read ON runtime.%I', t);
        EXECUTE format('DROP POLICY eraser_delete ON runtime.%I', t);
        EXECUTE format('REVOKE ALL ON runtime.%I FROM alveola_data_eraser', t);
        EXECUTE format('GRANT SELECT (tenant_id), DELETE ON runtime.%I TO alveola_runtime_eraser', t);
        EXECUTE format($f$CREATE POLICY runtime_eraser_read ON runtime.%I FOR SELECT TO alveola_runtime_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
        EXECUTE format($f$CREATE POLICY runtime_eraser_delete ON runtime.%I FOR DELETE TO alveola_runtime_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    END LOOP;
END
$$;
-- +goose StatementEnd

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.bus_deliveries TO alveola_svc_runtime;
CREATE POLICY bus_deliveries_runtime ON platform.bus_deliveries TO alveola_svc_runtime
    USING (consumer LIKE 'runtime.%') WITH CHECK (consumer LIKE 'runtime.%');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DROP POLICY bus_deliveries_runtime ON platform.bus_deliveries;
REVOKE ALL ON platform.bus_deliveries FROM alveola_svc_runtime;

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['device_commands'] LOOP
        EXECUTE format('DROP POLICY runtime_eraser_delete ON runtime.%I', t);
        EXECUTE format('DROP POLICY runtime_eraser_read ON runtime.%I', t);
        EXECUTE format('REVOKE ALL ON runtime.%I FROM alveola_runtime_eraser', t);
        EXECUTE format('GRANT SELECT (tenant_id), DELETE ON runtime.%I TO alveola_data_eraser', t);
        EXECUTE format($f$CREATE POLICY eraser_read ON runtime.%I FOR SELECT TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
        EXECUTE format($f$CREATE POLICY eraser_delete ON runtime.%I FOR DELETE TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    END LOOP;
END
$$;
-- +goose StatementEnd
REVOKE USAGE ON SCHEMA runtime FROM alveola_runtime_eraser;

ALTER POLICY publisher_lease ON runtime.outbox TO alveola_outbox_publisher;
ALTER POLICY publisher_read ON runtime.outbox TO alveola_outbox_publisher;
REVOKE ALL ON runtime.outbox FROM alveola_runtime_publisher;
REVOKE USAGE ON SCHEMA runtime FROM alveola_runtime_publisher;

GRANT USAGE ON SCHEMA runtime TO alveola_app;
-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_svc_runtime' AND table_schema = 'runtime'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON runtime.%I TO alveola_app', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'runtime' AND c.relkind = 'S' AND a.grantee = 'alveola_svc_runtime'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE runtime.%I TO alveola_app', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'runtime'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_svc_runtime'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_app', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_svc_runtime', r.func);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname
        FROM pg_policies
        WHERE 'alveola_svc_runtime' = ANY (roles)
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO alveola_app', r.policyname, r.schemaname, r.tablename);
    END LOOP;
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM alveola_runtime', current_database());
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA runtime FROM alveola_svc_runtime;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA runtime FROM alveola_svc_runtime;
REVOKE USAGE ON SCHEMA runtime, platform FROM alveola_svc_runtime;
-- Роли не удаляются: они общие для кластера (шаблон тестов, вторая база
-- dev).
REVOKE alveola_runtime_publisher FROM alveola;
REVOKE alveola_runtime_eraser FROM alveola;
REVOKE alveola_svc_runtime FROM alveola;
REVOKE alveola_liveness_seeder FROM alveola_runtime;
REVOKE alveola_dlq_writer FROM alveola_runtime;
REVOKE alveola_runtime_eraser FROM alveola_runtime;
REVOKE alveola_runtime_publisher FROM alveola_runtime;
REVOKE alveola_svc_runtime FROM alveola_runtime;
