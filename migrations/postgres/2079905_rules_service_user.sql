-- +goose Up
-- R2.5.4 — пользователь базы сервиса Monitoring & Rules по шаблону R2.5.1–R2.5.3
-- (00-conventions.md, раздел 10.1): права только на схему rules — правила,
-- тревоги, состояние оценки, проекция площадок, очередь напоминаний river и
-- исходящая таблица rules.outbox.
--
-- alveola_svc_rules — группа прав на схему. Права, политики и функции
-- рабочей роли переходят на неё; пользователь alveola входит в неё с
-- наследованием, пока модуль работает в монолите: отзыв и возврат — одно
-- членство, его ведёт `alveola migrate service-access` по значению
-- services.monitoring. Роль alveola_app остаётся в политиках как адресат.
--
-- alveola_rules_publisher — строка И-18: аренда и отметка записей
-- rules.outbox публикатором шины сервиса (общая И-3 охватывает исходящие
-- таблицы всех модулей). alveola_rules_eraser — строка И-19: удаление данных
-- организации в схеме rules; общая И-13 охватывает все схемы, поэтому
-- таблицы модуля переходят от неё к своей роли, как у И-16.
--
-- platform.bus_deliveries — строки потребителей сервиса (префикс
-- monitoring.). alveola_dlq_writer (И-7) — запись отказа рядом с *.dlq.v1.
--
-- alveola_monitoring — пользователь входа. Пароль и LOGIN задают
-- bootstrap.sql (dev, тесты) и managed.roles CloudNativePG (кластер).
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_svc_rules') THEN
        CREATE ROLE alveola_svc_rules NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_rules_publisher') THEN
        CREATE ROLE alveola_rules_publisher NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_rules_eraser') THEN
        CREATE ROLE alveola_rules_eraser NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_monitoring') THEN
        CREATE ROLE alveola_monitoring NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO alveola_monitoring', current_database());
END
$$;
-- +goose StatementEnd

GRANT alveola_svc_rules TO alveola_monitoring WITH INHERIT TRUE, SET FALSE;
GRANT alveola_rules_publisher TO alveola_monitoring WITH INHERIT FALSE, SET TRUE;
GRANT alveola_rules_eraser TO alveola_monitoring WITH INHERIT FALSE, SET TRUE;
GRANT alveola_dlq_writer TO alveola_monitoring WITH INHERIT FALSE, SET TRUE;
GRANT alveola_svc_rules TO alveola WITH INHERIT TRUE, SET FALSE;
GRANT alveola_rules_eraser TO alveola WITH INHERIT FALSE, SET TRUE;
-- Монолиту роль публикатора не нужна (у него И-3), но реестр проверяется
-- от его имени, как у И-17.
GRANT alveola_rules_publisher TO alveola WITH INHERIT FALSE, SET TRUE;

GRANT USAGE ON SCHEMA rules, platform TO alveola_svc_rules;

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
        WHERE grantee = 'alveola_app' AND table_schema = 'rules'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON rules.%I TO alveola_svc_rules', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'rules' AND c.relkind = 'S' AND a.grantee = 'alveola_app'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE rules.%I TO alveola_svc_rules', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'rules'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_app'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_svc_rules', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_app', r.func);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname
        FROM pg_policies
        WHERE 'alveola_app' = ANY (roles) AND schemaname = 'rules'
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO alveola_app, alveola_svc_rules',
            r.policyname, r.schemaname, r.tablename);
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA rules FROM alveola_app;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA rules FROM alveola_app;
REVOKE USAGE ON SCHEMA rules FROM alveola_app;

-- Публикатор шины сервиса: те же политики, что у И-3.
GRANT USAGE ON SCHEMA rules TO alveola_rules_publisher;
GRANT SELECT, UPDATE (published_at, locked_until, attempts, last_error) ON rules.outbox TO alveola_rules_publisher;
ALTER POLICY publisher_read ON rules.outbox TO alveola_outbox_publisher, alveola_rules_publisher;
ALTER POLICY publisher_lease ON rules.outbox TO alveola_outbox_publisher, alveola_rules_publisher;

-- Удаление данных организации: таблицы модуля переходят от И-13 к своей
-- роли (исходящая таблица остаётся у И-13 и И-12 — это задания
-- планировщика по всем исходящим таблицам).
GRANT USAGE ON SCHEMA rules TO alveola_rules_eraser;
-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['rules', 'alerts', 'rule_eval_state', 'device_sites'] LOOP
        EXECUTE format('DROP POLICY eraser_read ON rules.%I', t);
        EXECUTE format('DROP POLICY eraser_delete ON rules.%I', t);
        EXECUTE format('REVOKE ALL ON rules.%I FROM alveola_data_eraser', t);
        EXECUTE format('GRANT SELECT (tenant_id), DELETE ON rules.%I TO alveola_rules_eraser', t);
        EXECUTE format($f$CREATE POLICY rules_eraser_read ON rules.%I FOR SELECT TO alveola_rules_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
        EXECUTE format($f$CREATE POLICY rules_eraser_delete ON rules.%I FOR DELETE TO alveola_rules_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    END LOOP;
END
$$;
-- +goose StatementEnd

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.bus_deliveries TO alveola_svc_rules;
CREATE POLICY bus_deliveries_rules ON platform.bus_deliveries TO alveola_svc_rules
    USING (consumer LIKE 'monitoring.%') WITH CHECK (consumer LIKE 'monitoring.%');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DROP POLICY bus_deliveries_rules ON platform.bus_deliveries;
REVOKE ALL ON platform.bus_deliveries FROM alveola_svc_rules;

-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['rules', 'alerts', 'rule_eval_state', 'device_sites'] LOOP
        EXECUTE format('DROP POLICY rules_eraser_delete ON rules.%I', t);
        EXECUTE format('DROP POLICY rules_eraser_read ON rules.%I', t);
        EXECUTE format('REVOKE ALL ON rules.%I FROM alveola_rules_eraser', t);
        EXECUTE format('GRANT SELECT (tenant_id), DELETE ON rules.%I TO alveola_data_eraser', t);
        EXECUTE format($f$CREATE POLICY eraser_read ON rules.%I FOR SELECT TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
        EXECUTE format($f$CREATE POLICY eraser_delete ON rules.%I FOR DELETE TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    END LOOP;
END
$$;
-- +goose StatementEnd
REVOKE USAGE ON SCHEMA rules FROM alveola_rules_eraser;

ALTER POLICY publisher_lease ON rules.outbox TO alveola_outbox_publisher;
ALTER POLICY publisher_read ON rules.outbox TO alveola_outbox_publisher;
REVOKE ALL ON rules.outbox FROM alveola_rules_publisher;
REVOKE USAGE ON SCHEMA rules FROM alveola_rules_publisher;

GRANT USAGE ON SCHEMA rules TO alveola_app;
-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_svc_rules' AND table_schema = 'rules'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON rules.%I TO alveola_app', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT c.relname, string_agg(a.privilege_type, ', ') AS privileges
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        CROSS JOIN LATERAL aclexplode(c.relacl) a
        WHERE n.nspname = 'rules' AND c.relkind = 'S' AND a.grantee = 'alveola_svc_rules'::regrole
        GROUP BY c.relname
    LOOP
        EXECUTE format('GRANT %s ON SEQUENCE rules.%I TO alveola_app', r.privileges, r.relname);
    END LOOP;
    FOR r IN
        SELECT p.oid::regprocedure::text AS func
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'rules'
          AND EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee = 'alveola_svc_rules'::regrole)
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO alveola_app', r.func);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM alveola_svc_rules', r.func);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname
        FROM pg_policies
        WHERE 'alveola_svc_rules' = ANY (roles)
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO alveola_app', r.policyname, r.schemaname, r.tablename);
    END LOOP;
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM alveola_monitoring', current_database());
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA rules FROM alveola_svc_rules;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA rules FROM alveola_svc_rules;
REVOKE USAGE ON SCHEMA rules, platform FROM alveola_svc_rules;
-- Роли не удаляются: они общие для кластера (шаблон тестов, вторая база
-- dev).
REVOKE alveola_rules_publisher FROM alveola;
REVOKE alveola_rules_eraser FROM alveola;
REVOKE alveola_svc_rules FROM alveola;
REVOKE alveola_dlq_writer FROM alveola_monitoring;
REVOKE alveola_rules_eraser FROM alveola_monitoring;
REVOKE alveola_rules_publisher FROM alveola_monitoring;
REVOKE alveola_svc_rules FROM alveola_monitoring;
