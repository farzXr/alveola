-- +goose Up
-- R2.5.6 — пользователь базы сервиса Identity & Access по шаблону R2.5.1–R2.5.5:
-- права только на схему profiles — профили пользователей и настройки
-- корпоративного входа. Исключение — platform.tenant_keys (ключи
-- организаций общие, как у R2.5.2).
--
-- alveola_svc_profiles — группа прав на схему; членство alveola ведёт
-- `alveola migrate service-access` по services.identity.
--
-- alveola_profiles_eraser — строка И-26: удаление профилей и настроек
-- входа организации (общая И-13 охватывает все схемы).
--
-- platform.bus_deliveries — строки потребителей сервиса (префикс
-- identity.). alveola_dlq_writer (И-7) — запись отказа рядом с *.dlq.v1.
--
-- alveola_identity — пользователь входа. Пароль и LOGIN задают
-- bootstrap.sql (dev, тесты) и managed.roles CloudNativePG (кластер).
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_svc_profiles') THEN
        CREATE ROLE alveola_svc_profiles NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_profiles_eraser') THEN
        CREATE ROLE alveola_profiles_eraser NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_identity') THEN
        CREATE ROLE alveola_identity NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO alveola_identity', current_database());
END
$$;
-- +goose StatementEnd

GRANT alveola_svc_profiles TO alveola_identity WITH INHERIT TRUE, SET FALSE;
GRANT alveola_profiles_eraser TO alveola_identity WITH INHERIT FALSE, SET TRUE;
GRANT alveola_dlq_writer TO alveola_identity WITH INHERIT FALSE, SET TRUE;
GRANT alveola_svc_profiles TO alveola WITH INHERIT TRUE, SET FALSE;
GRANT alveola_profiles_eraser TO alveola WITH INHERIT FALSE, SET TRUE;

GRANT USAGE ON SCHEMA profiles, platform TO alveola_svc_profiles;
GRANT SELECT, INSERT ON platform.tenant_keys TO alveola_svc_profiles;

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
        WHERE grantee = 'alveola_app' AND table_schema = 'profiles'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON profiles.%I TO alveola_svc_profiles', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'profiles' AND c.relkind = 'S' AND a.grantee = 'alveola_app'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE profiles.%I TO alveola_svc_profiles', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'profiles'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_app'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_svc_profiles', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_app', r.func);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname, roles
        FROM pg_policies
        WHERE 'alveola_app' = ANY (roles) AND (schemaname = 'profiles' OR (schemaname = 'platform' AND tablename = 'tenant_keys'))
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO %s', r.policyname, r.schemaname, r.tablename,
            (SELECT string_agg(quote_ident(x), ', ') FROM unnest(array_append(r.roles, 'alveola_svc_profiles'::name)) x));
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA profiles FROM alveola_app;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA profiles FROM alveola_app;
REVOKE USAGE ON SCHEMA profiles FROM alveola_app;

-- Удаление данных организации: таблицы модуля переходят от И-13 к своей
-- роли, как у И-16 и И-19 (исходящая таблица остаётся у И-13 и И-12 —
-- задания планировщика по всем исходящим таблицам).
GRANT USAGE ON SCHEMA profiles TO alveola_profiles_eraser;
-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['profiles', 'sso_configs'] LOOP
        EXECUTE format('DROP POLICY eraser_read ON profiles.%I', t);
        EXECUTE format('DROP POLICY eraser_delete ON profiles.%I', t);
        EXECUTE format('REVOKE ALL ON profiles.%I FROM alveola_data_eraser', t);
        EXECUTE format('GRANT SELECT (tenant_id), DELETE ON profiles.%I TO alveola_profiles_eraser', t);
        EXECUTE format($f$CREATE POLICY profiles_eraser_read ON profiles.%I FOR SELECT TO alveola_profiles_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
        EXECUTE format($f$CREATE POLICY profiles_eraser_delete ON profiles.%I FOR DELETE TO alveola_profiles_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    END LOOP;
END
$$;
-- +goose StatementEnd
-- В схеме profiles нет исходящей таблицы: И-13 она больше не нужна.
REVOKE USAGE ON SCHEMA profiles FROM alveola_data_eraser;

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.bus_deliveries TO alveola_svc_profiles;
CREATE POLICY bus_deliveries_identity ON platform.bus_deliveries TO alveola_svc_profiles
    USING (consumer LIKE 'identity.%') WITH CHECK (consumer LIKE 'identity.%');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DROP POLICY bus_deliveries_identity ON platform.bus_deliveries;
REVOKE ALL ON platform.bus_deliveries FROM alveola_svc_profiles;

GRANT USAGE ON SCHEMA profiles TO alveola_data_eraser;

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['profiles', 'sso_configs'] LOOP
        EXECUTE format('DROP POLICY profiles_eraser_delete ON profiles.%I', t);
        EXECUTE format('DROP POLICY profiles_eraser_read ON profiles.%I', t);
        EXECUTE format('REVOKE ALL ON profiles.%I FROM alveola_profiles_eraser', t);
        EXECUTE format('GRANT SELECT (tenant_id), DELETE ON profiles.%I TO alveola_data_eraser', t);
        EXECUTE format($f$CREATE POLICY eraser_read ON profiles.%I FOR SELECT TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
        EXECUTE format($f$CREATE POLICY eraser_delete ON profiles.%I FOR DELETE TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    END LOOP;
END
$$;
-- +goose StatementEnd
REVOKE USAGE ON SCHEMA profiles FROM alveola_profiles_eraser;

GRANT USAGE ON SCHEMA profiles TO alveola_app;
-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_svc_profiles' AND table_schema = 'profiles'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON profiles.%I TO alveola_app', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'profiles' AND c.relkind = 'S' AND a.grantee = 'alveola_svc_profiles'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE profiles.%I TO alveola_app', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'profiles'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_svc_profiles'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_app', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_svc_profiles', r.func);
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA profiles FROM alveola_svc_profiles;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA profiles FROM alveola_svc_profiles;

-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT schemaname, tablename, policyname, roles
        FROM pg_policies
        WHERE 'alveola_svc_profiles' = ANY (roles) AND policyname NOT LIKE 'bus_deliveries_%'
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO %s', r.policyname, r.schemaname, r.tablename,
            (SELECT string_agg(quote_ident(x), ', ') FROM unnest(array_remove(r.roles, 'alveola_svc_profiles'::name)) x));
    END LOOP;
END
$$;
-- +goose StatementEnd
REVOKE ALL ON platform.tenant_keys FROM alveola_svc_profiles;
REVOKE USAGE ON SCHEMA profiles, platform FROM alveola_svc_profiles;

-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM alveola_identity', current_database());
END
$$;
-- +goose StatementEnd
-- Роли не удаляются: они общие для кластера (шаблон тестов, вторая база
-- dev).
REVOKE alveola_profiles_eraser FROM alveola;
REVOKE alveola_svc_profiles FROM alveola;
REVOKE alveola_dlq_writer FROM alveola_identity;
REVOKE alveola_profiles_eraser FROM alveola_identity;
REVOKE alveola_svc_profiles FROM alveola_identity;
