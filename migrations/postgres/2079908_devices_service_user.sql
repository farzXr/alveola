-- +goose Up
-- R2.5.5 — пользователь базы сервиса devices (Device Identity и Device
-- Provisioning, общее ядро) по шаблону R2.5.1–R2.5.4 (00-conventions.md,
-- раздел 10.1): права только на схему devices — реестр устройств, коды
-- привязки, сертификаты, список отзыва, прошивки, очередь заданий схемы и
-- исходящая таблица devices.outbox.
--
-- alveola_svc_devices — группа прав на схему; отзыв и возврат членства
-- alveola ведёт `alveola migrate service-access` по services.devices.
--
-- alveola_devices_publisher — строка И-23 (публикатор devices.outbox):
-- шина сервиса и публикатор отношений устройств.
--
-- И-8 закрывается как межсхемное чтение: alveola_liveness_seeder остаётся
-- ролью схемы devices (засев индекса обхода через порт Device Identity,
-- сверка отношений устройств), а отметки недоставленных команд в
-- runtime.device_commands засевает новая роль alveola_runtime_seeder —
-- строка И-22. Пользователь Device Runtime теряет alveola_liveness_seeder.
--
-- platform.bus_deliveries — строки потребителей сервиса (префиксы device. и
-- provisioning.).
--
-- alveola_devices — пользователь входа. Пароль и LOGIN задают bootstrap.sql
-- (dev, тесты) и managed.roles CloudNativePG (кластер).
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_svc_devices') THEN
        CREATE ROLE alveola_svc_devices NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_devices_publisher') THEN
        CREATE ROLE alveola_devices_publisher NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_runtime_seeder') THEN
        CREATE ROLE alveola_runtime_seeder NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_devices') THEN
        CREATE ROLE alveola_devices NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO alveola_devices', current_database());
END
$$;
-- +goose StatementEnd

-- И-22: засев отметок недоставленных команд — те же три колонки и то же
-- условие, что были у И-8.
DROP POLICY liveness_seed ON runtime.device_commands;
REVOKE ALL ON runtime.device_commands FROM alveola_liveness_seeder;
REVOKE USAGE ON SCHEMA runtime FROM alveola_liveness_seeder;
GRANT USAGE ON SCHEMA runtime TO alveola_runtime_seeder;
GRANT SELECT (device_id, state, expires_at) ON runtime.device_commands TO alveola_runtime_seeder;
CREATE POLICY runtime_seed ON runtime.device_commands
    FOR SELECT TO alveola_runtime_seeder
    USING (state = 'ACCEPTED');
REVOKE alveola_liveness_seeder FROM alveola_runtime;
GRANT alveola_runtime_seeder TO alveola_runtime WITH INHERIT FALSE, SET TRUE;
GRANT alveola_runtime_seeder TO alveola WITH INHERIT FALSE, SET TRUE;

GRANT alveola_svc_devices TO alveola_devices WITH INHERIT TRUE, SET FALSE;
GRANT alveola_devices_publisher TO alveola_devices WITH INHERIT FALSE, SET TRUE;
GRANT alveola_binder TO alveola_devices WITH INHERIT FALSE, SET TRUE;
GRANT alveola_platform_admin TO alveola_devices WITH INHERIT FALSE, SET TRUE;
GRANT alveola_validator TO alveola_devices WITH INHERIT FALSE, SET TRUE;
GRANT alveola_provisioner TO alveola_devices WITH INHERIT FALSE, SET TRUE;
GRANT alveola_liveness_seeder TO alveola_devices WITH INHERIT FALSE, SET TRUE;
GRANT alveola_dlq_writer TO alveola_devices WITH INHERIT FALSE, SET TRUE;
GRANT alveola_dlq_reader TO alveola_devices WITH INHERIT FALSE, SET TRUE;
GRANT alveola_svc_devices TO alveola WITH INHERIT TRUE, SET FALSE;
-- Публикатор отношений устройств (alveola outbox-publisher device) берёт
-- И-23 и в образе монолита.
GRANT alveola_devices_publisher TO alveola WITH INHERIT FALSE, SET TRUE;

GRANT USAGE ON SCHEMA devices, platform TO alveola_svc_devices;

-- Права, политики и функции рабочей роли переходят на группу перебором
-- каталога, как у R2.5.4.
-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_app' AND table_schema = 'devices'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON devices.%I TO alveola_svc_devices', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'devices' AND c.relkind = 'S' AND a.grantee = 'alveola_app'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE devices.%I TO alveola_svc_devices', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'devices'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_app'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_svc_devices', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_app', r.func);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname
        FROM pg_policies
        WHERE 'alveola_app' = ANY (roles) AND schemaname = 'devices'
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO alveola_app, alveola_svc_devices',
            r.policyname, r.schemaname, r.tablename);
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA devices FROM alveola_app;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA devices FROM alveola_app;
REVOKE USAGE ON SCHEMA devices FROM alveola_app;

-- Публикатор devices.outbox: те же политики, что у И-3.
GRANT USAGE ON SCHEMA devices TO alveola_devices_publisher;
GRANT SELECT, UPDATE (published_at, locked_until, attempts, last_error) ON devices.outbox TO alveola_devices_publisher;
ALTER POLICY publisher_read ON devices.outbox TO alveola_outbox_publisher, alveola_devices_publisher;
ALTER POLICY publisher_lease ON devices.outbox TO alveola_outbox_publisher, alveola_devices_publisher;

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.bus_deliveries TO alveola_svc_devices;
CREATE POLICY bus_deliveries_devices ON platform.bus_deliveries TO alveola_svc_devices
    USING (consumer LIKE 'device.%' OR consumer LIKE 'provisioning.%')
    WITH CHECK (consumer LIKE 'device.%' OR consumer LIKE 'provisioning.%');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DROP POLICY bus_deliveries_devices ON platform.bus_deliveries;
REVOKE ALL ON platform.bus_deliveries FROM alveola_svc_devices;

ALTER POLICY publisher_lease ON devices.outbox TO alveola_outbox_publisher;
ALTER POLICY publisher_read ON devices.outbox TO alveola_outbox_publisher;
REVOKE ALL ON devices.outbox FROM alveola_devices_publisher;
REVOKE USAGE ON SCHEMA devices FROM alveola_devices_publisher;

GRANT USAGE ON SCHEMA devices TO alveola_app;
-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_svc_devices' AND table_schema = 'devices'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON devices.%I TO alveola_app', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'devices' AND c.relkind = 'S' AND a.grantee = 'alveola_svc_devices'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE devices.%I TO alveola_app', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'devices'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_svc_devices'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_app', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_svc_devices', r.func);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname
        FROM pg_policies
        WHERE 'alveola_svc_devices' = ANY (roles)
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO alveola_app', r.policyname, r.schemaname, r.tablename);
    END LOOP;
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM alveola_devices', current_database());
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA devices FROM alveola_svc_devices;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA devices FROM alveola_svc_devices;
REVOKE USAGE ON SCHEMA devices, platform FROM alveola_svc_devices;
-- Роли не удаляются: они общие для кластера (шаблон тестов, вторая база
-- dev).
REVOKE alveola_devices_publisher FROM alveola;
REVOKE alveola_svc_devices FROM alveola;
REVOKE alveola_dlq_reader FROM alveola_devices;
REVOKE alveola_dlq_writer FROM alveola_devices;
REVOKE alveola_liveness_seeder FROM alveola_devices;
REVOKE alveola_provisioner FROM alveola_devices;
REVOKE alveola_validator FROM alveola_devices;
REVOKE alveola_platform_admin FROM alveola_devices;
REVOKE alveola_binder FROM alveola_devices;
REVOKE alveola_devices_publisher FROM alveola_devices;
REVOKE alveola_svc_devices FROM alveola_devices;

REVOKE alveola_runtime_seeder FROM alveola;
REVOKE alveola_runtime_seeder FROM alveola_runtime;
GRANT alveola_liveness_seeder TO alveola_runtime WITH INHERIT FALSE, SET TRUE;
DROP POLICY runtime_seed ON runtime.device_commands;
REVOKE ALL ON runtime.device_commands FROM alveola_runtime_seeder;
REVOKE USAGE ON SCHEMA runtime FROM alveola_runtime_seeder;
GRANT USAGE ON SCHEMA runtime TO alveola_liveness_seeder;
GRANT SELECT (device_id, state, expires_at) ON runtime.device_commands TO alveola_liveness_seeder;
CREATE POLICY liveness_seed ON runtime.device_commands
    FOR SELECT TO alveola_liveness_seeder
    USING (state = 'ACCEPTED');
