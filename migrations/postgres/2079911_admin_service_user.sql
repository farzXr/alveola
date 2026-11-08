-- +goose Up
-- R2.5.6 — пользователь базы сервиса Platform Admin по шаблону R2.5.1–R2.5.5:
-- права только на схему audit — журнал операторов, журнал действий
-- организаций, инциденты и окна обслуживания сводки состояния.
-- Исключение — platform.tenant_keys: ключи организаций общие (чтение и
-- запись — как у рабочей роли, уничтожение — И-14).
--
-- alveola_svc_audit — группа прав на схему; членство alveola ведёт
-- `alveola migrate service-access` по services.admin.
--
-- Служебные роли схемы — как есть: alveola_audit_writer (запись журнала
-- операторов), И-9 (alveola_audit_reader), И-14 (alveola_key_shredder).
-- Очистку журнала действий (И-15) и его удаление по заявке (И-13) делает
-- планировщик: это задания по сроку хранения и саги, а не модуль admin.
--
-- platform.bus_deliveries — строки потребителей сервиса (префикс admin.).
--
-- alveola_admin — пользователь входа. Пароль и LOGIN задают bootstrap.sql
-- (dev, тесты) и managed.roles CloudNativePG (кластер).
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_svc_audit') THEN
        CREATE ROLE alveola_svc_audit NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_admin') THEN
        CREATE ROLE alveola_admin NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO alveola_admin', current_database());
END
$$;
-- +goose StatementEnd

GRANT alveola_svc_audit TO alveola_admin WITH INHERIT TRUE, SET FALSE;
GRANT alveola_audit_writer TO alveola_admin WITH INHERIT FALSE, SET TRUE;
GRANT alveola_audit_reader TO alveola_admin WITH INHERIT FALSE, SET TRUE;
GRANT alveola_key_shredder TO alveola_admin WITH INHERIT FALSE, SET TRUE;
GRANT alveola_dlq_writer TO alveola_admin WITH INHERIT FALSE, SET TRUE;
GRANT alveola_svc_audit TO alveola WITH INHERIT TRUE, SET FALSE;

GRANT USAGE ON SCHEMA audit, platform TO alveola_svc_audit;
GRANT SELECT, INSERT ON platform.tenant_keys TO alveola_svc_audit;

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
        WHERE grantee = 'alveola_app' AND table_schema = 'audit'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON audit.%I TO alveola_svc_audit', r.privileges, r.table_name);
    END LOOP;
    -- Права на столбцы (UPDATE (expires_at) журнала действий, R2.7.1):
    -- role_table_grants их не показывает.
    FOR r IN
        SELECT c.relname, a.attname, string_agg(x.privilege_type, ', ') AS privileges
        FROM pg_attribute a
        JOIN pg_class c ON c.oid = a.attrelid
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(a.attacl) x
        WHERE n.nspname = 'audit' AND a.attnum > 0 AND NOT a.attisdropped AND x.grantee = 'alveola_app'::regrole
        GROUP BY c.relname, a.attname
    LOOP
        EXECUTE format('GRANT %s (%I) ON audit.%I TO alveola_svc_audit', r.privileges, r.attname, r.relname);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'audit' AND c.relkind = 'S' AND a.grantee = 'alveola_app'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE audit.%I TO alveola_svc_audit', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'audit'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_app'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_svc_audit', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_app', r.func);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname, roles
        FROM pg_policies
        WHERE 'alveola_app' = ANY (roles) AND (schemaname = 'audit' OR (schemaname = 'platform' AND tablename = 'tenant_keys'))
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO %s', r.policyname, r.schemaname, r.tablename,
            (SELECT string_agg(quote_ident(x), ', ') FROM unnest(array_append(r.roles, 'alveola_svc_audit'::name)) x));
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA audit FROM alveola_app;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA audit FROM alveola_app;
REVOKE USAGE ON SCHEMA audit FROM alveola_app;

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.bus_deliveries TO alveola_svc_audit;
CREATE POLICY bus_deliveries_admin ON platform.bus_deliveries TO alveola_svc_audit
    USING (consumer LIKE 'admin.%') WITH CHECK (consumer LIKE 'admin.%');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DROP POLICY bus_deliveries_admin ON platform.bus_deliveries;
REVOKE ALL ON platform.bus_deliveries FROM alveola_svc_audit;

GRANT USAGE ON SCHEMA audit TO alveola_app;
-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_svc_audit' AND table_schema = 'audit'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON audit.%I TO alveola_app', r.privileges, r.table_name);
    END LOOP;
    -- Права на столбцы (UPDATE (expires_at) журнала действий, R2.7.1):
    -- role_table_grants их не показывает.
    FOR r IN
        SELECT c.relname, a.attname, string_agg(x.privilege_type, ', ') AS privileges
        FROM pg_attribute a
        JOIN pg_class c ON c.oid = a.attrelid
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(a.attacl) x
        WHERE n.nspname = 'audit' AND a.attnum > 0 AND NOT a.attisdropped AND x.grantee = 'alveola_svc_audit'::regrole
        GROUP BY c.relname, a.attname
    LOOP
        EXECUTE format('GRANT %s (%I) ON audit.%I TO alveola_app', r.privileges, r.attname, r.relname);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'audit' AND c.relkind = 'S' AND a.grantee = 'alveola_svc_audit'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE audit.%I TO alveola_app', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'audit'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_svc_audit'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_app', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_svc_audit', r.func);
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA audit FROM alveola_svc_audit;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA audit FROM alveola_svc_audit;

-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT schemaname, tablename, policyname, roles
        FROM pg_policies
        WHERE 'alveola_svc_audit' = ANY (roles) AND policyname NOT LIKE 'bus_deliveries_%'
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO %s', r.policyname, r.schemaname, r.tablename,
            (SELECT string_agg(quote_ident(x), ', ') FROM unnest(array_remove(r.roles, 'alveola_svc_audit'::name)) x));
    END LOOP;
END
$$;
-- +goose StatementEnd
REVOKE ALL ON platform.tenant_keys FROM alveola_svc_audit;
REVOKE USAGE ON SCHEMA audit, platform FROM alveola_svc_audit;

-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM alveola_admin', current_database());
END
$$;
-- +goose StatementEnd
-- Роли не удаляются: они общие для кластера (шаблон тестов, вторая база
-- dev).
REVOKE alveola_svc_audit FROM alveola;
REVOKE alveola_dlq_writer FROM alveola_admin;
REVOKE alveola_key_shredder FROM alveola_admin;
REVOKE alveola_audit_reader FROM alveola_admin;
REVOKE alveola_audit_writer FROM alveola_admin;
REVOKE alveola_svc_audit FROM alveola_admin;
