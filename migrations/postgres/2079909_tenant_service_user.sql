-- +goose Up
-- R2.5.6 — пользователь базы сервиса Tenant Management по шаблону R2.5.1–R2.5.5
-- (00-conventions.md, раздел 10.1): права только на схему tenants —
-- организации, участники, приглашения, площадки, заявки на данные,
-- проекции занятого правилами и устройствами, очередь заданий схемы
-- (пробный период) и исходящая таблица tenants.outbox. Исключение —
-- platform.tenant_keys (ключи организаций общие, как у R2.5.2).
--
-- alveola_svc_tenants — группа прав на схему; отзыв и возврат членства
-- alveola ведёт `alveola migrate service-access` по services.tenant.
--
-- alveola_tenants_publisher — строка И-24: аренда и отметка записей
-- tenants.outbox шиной сервиса и публикатором отношений (общая И-3
-- охватывает исходящие таблицы всех модулей, И-17 и И-23 — так же).
-- alveola_tenants_eraser — строка И-25: удаление данных организации в
-- схеме tenants (общая И-13 охватывает все схемы, как у И-16 и И-19).
-- И-5 (alveola_invitation_reader) и И-6 (alveola_tenant_scanner) — роли
-- схемы tenants: пользователь сервиса получает их как есть.
--
-- platform.bus_deliveries — строки потребителей сервиса (префикс tenant.).
--
-- alveola_tenant — пользователь входа. Пароль и LOGIN задают bootstrap.sql
-- (dev, тесты) и managed.roles CloudNativePG (кластер).
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_svc_tenants') THEN
        CREATE ROLE alveola_svc_tenants NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_tenants_publisher') THEN
        CREATE ROLE alveola_tenants_publisher NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_tenants_eraser') THEN
        CREATE ROLE alveola_tenants_eraser NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_tenant') THEN
        CREATE ROLE alveola_tenant NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO alveola_tenant', current_database());
END
$$;
-- +goose StatementEnd

GRANT alveola_svc_tenants TO alveola_tenant WITH INHERIT TRUE, SET FALSE;
GRANT alveola_tenants_publisher TO alveola_tenant WITH INHERIT FALSE, SET TRUE;
GRANT alveola_tenants_eraser TO alveola_tenant WITH INHERIT FALSE, SET TRUE;
GRANT alveola_invitation_reader TO alveola_tenant WITH INHERIT FALSE, SET TRUE;
GRANT alveola_tenant_scanner TO alveola_tenant WITH INHERIT FALSE, SET TRUE;
GRANT alveola_dlq_writer TO alveola_tenant WITH INHERIT FALSE, SET TRUE;
GRANT alveola_svc_tenants TO alveola WITH INHERIT TRUE, SET FALSE;
GRANT alveola_tenants_eraser TO alveola WITH INHERIT FALSE, SET TRUE;
GRANT alveola_tenants_publisher TO alveola WITH INHERIT FALSE, SET TRUE;
-- Публикатор отношений организаций (alveola outbox-publisher tenant) в
-- образе монолита берёт И-24, как И-23 у устройств.

GRANT USAGE ON SCHEMA tenants, platform TO alveola_svc_tenants;
GRANT SELECT, INSERT ON platform.tenant_keys TO alveola_svc_tenants;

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
        WHERE grantee = 'alveola_app' AND table_schema = 'tenants'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON tenants.%I TO alveola_svc_tenants', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'tenants' AND c.relkind = 'S' AND a.grantee = 'alveola_app'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE tenants.%I TO alveola_svc_tenants', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'tenants'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_app'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_svc_tenants', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_app', r.func);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname, roles
        FROM pg_policies
        WHERE 'alveola_app' = ANY (roles) AND (schemaname = 'tenants' OR (schemaname = 'platform' AND tablename = 'tenant_keys'))
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO %s', r.policyname, r.schemaname, r.tablename,
            (SELECT string_agg(quote_ident(x), ', ') FROM unnest(array_append(r.roles, 'alveola_svc_tenants'::name)) x));
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA tenants FROM alveola_app;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA tenants FROM alveola_app;
REVOKE USAGE ON SCHEMA tenants FROM alveola_app;

-- Публикатор tenants.outbox: те же политики, что у И-3.
GRANT USAGE ON SCHEMA tenants TO alveola_tenants_publisher;
GRANT SELECT, UPDATE (published_at, locked_until, attempts, last_error) ON tenants.outbox TO alveola_tenants_publisher;
ALTER POLICY publisher_read ON tenants.outbox TO alveola_outbox_publisher, alveola_tenants_publisher;
ALTER POLICY publisher_lease ON tenants.outbox TO alveola_outbox_publisher, alveola_tenants_publisher;

-- Удаление данных организации: таблицы модуля переходят от И-13 к своей
-- роли, как у И-16 и И-19 (исходящая таблица остаётся у И-13 и И-12 —
-- задания планировщика по всем исходящим таблицам).
GRANT USAGE ON SCHEMA tenants TO alveola_tenants_eraser;
-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['tenants', 'users', 'invitations', 'sites', 'user_site_roles'] LOOP
        EXECUTE format('DROP POLICY eraser_read ON tenants.%I', t);
        EXECUTE format('DROP POLICY eraser_delete ON tenants.%I', t);
        EXECUTE format('REVOKE ALL ON tenants.%I FROM alveola_data_eraser', t);
        EXECUTE format('GRANT SELECT (tenant_id), DELETE ON tenants.%I TO alveola_tenants_eraser', t);
        EXECUTE format($f$CREATE POLICY tenants_eraser_read ON tenants.%I FOR SELECT TO alveola_tenants_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
        EXECUTE format($f$CREATE POLICY tenants_eraser_delete ON tenants.%I FOR DELETE TO alveola_tenants_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    END LOOP;
END
$$;
-- +goose StatementEnd

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.bus_deliveries TO alveola_svc_tenants;
CREATE POLICY bus_deliveries_tenant ON platform.bus_deliveries TO alveola_svc_tenants
    USING (consumer LIKE 'tenant.%') WITH CHECK (consumer LIKE 'tenant.%');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DROP POLICY bus_deliveries_tenant ON platform.bus_deliveries;
REVOKE ALL ON platform.bus_deliveries FROM alveola_svc_tenants;

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['tenants', 'users', 'invitations', 'sites', 'user_site_roles'] LOOP
        EXECUTE format('DROP POLICY tenants_eraser_delete ON tenants.%I', t);
        EXECUTE format('DROP POLICY tenants_eraser_read ON tenants.%I', t);
        EXECUTE format('REVOKE ALL ON tenants.%I FROM alveola_tenants_eraser', t);
        EXECUTE format('GRANT SELECT (tenant_id), DELETE ON tenants.%I TO alveola_data_eraser', t);
        EXECUTE format($f$CREATE POLICY eraser_read ON tenants.%I FOR SELECT TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
        EXECUTE format($f$CREATE POLICY eraser_delete ON tenants.%I FOR DELETE TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    END LOOP;
END
$$;
-- +goose StatementEnd
REVOKE USAGE ON SCHEMA tenants FROM alveola_tenants_eraser;

ALTER POLICY publisher_lease ON tenants.outbox TO alveola_outbox_publisher;
ALTER POLICY publisher_read ON tenants.outbox TO alveola_outbox_publisher;
REVOKE ALL ON tenants.outbox FROM alveola_tenants_publisher;
REVOKE USAGE ON SCHEMA tenants FROM alveola_tenants_publisher;

GRANT USAGE ON SCHEMA tenants TO alveola_app;
-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_svc_tenants' AND table_schema = 'tenants'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON tenants.%I TO alveola_app', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'tenants' AND c.relkind = 'S' AND a.grantee = 'alveola_svc_tenants'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE tenants.%I TO alveola_app', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'tenants'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_svc_tenants'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_app', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_svc_tenants', r.func);
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA tenants FROM alveola_svc_tenants;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA tenants FROM alveola_svc_tenants;

-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT schemaname, tablename, policyname, roles
        FROM pg_policies
        WHERE 'alveola_svc_tenants' = ANY (roles) AND policyname NOT LIKE 'bus_deliveries_%'
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO %s', r.policyname, r.schemaname, r.tablename,
            (SELECT string_agg(quote_ident(x), ', ') FROM unnest(array_remove(r.roles, 'alveola_svc_tenants'::name)) x));
    END LOOP;
END
$$;
-- +goose StatementEnd
REVOKE ALL ON platform.tenant_keys FROM alveola_svc_tenants;
REVOKE USAGE ON SCHEMA tenants, platform FROM alveola_svc_tenants;

-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM alveola_tenant', current_database());
END
$$;
-- +goose StatementEnd
-- Роли не удаляются: они общие для кластера (шаблон тестов, вторая база
-- dev).
REVOKE alveola_tenants_publisher FROM alveola;
REVOKE alveola_tenants_eraser FROM alveola;
REVOKE alveola_svc_tenants FROM alveola;
REVOKE alveola_dlq_writer FROM alveola_tenant;
REVOKE alveola_tenant_scanner FROM alveola_tenant;
REVOKE alveola_invitation_reader FROM alveola_tenant;
REVOKE alveola_tenants_eraser FROM alveola_tenant;
REVOKE alveola_tenants_publisher FROM alveola_tenant;
REVOKE alveola_svc_tenants FROM alveola_tenant;
