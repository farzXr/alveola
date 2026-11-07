-- +goose Up
-- R2.5.3 — пользователь базы сервиса Telemetry Ingestion по шаблону R2.5.1
-- и R2.5.2 (00-conventions.md, раздел 10.1): у конвейера в PostgreSQL одна
-- таблица — исходящая ingestion.outbox (telemetry.validated), и права
-- сервиса ограничены ею.
--
-- alveola_svc_ingestion — группа прав на схему ingestion. Права рабочей
-- роли переходят на неё, а пользователь alveola входит в неё с
-- наследованием, пока конвейер работает в монолите: отзыв и возврат — одно
-- членство, его ведёт `alveola migrate service-access` по значению
-- services.telemetry_ingestion. Роль alveola_app остаётся в политике
-- таблицы: это адресат политики, а не права.
--
-- alveola_ingestion_publisher — строка И-17: аренда и отметка записей
-- ingestion.outbox публикатором шины сервиса. Общая роль И-3 охватывает
-- исходящие таблицы всех модулей, и с ней пользователь сервиса читал бы
-- события чужих контекстов. Роль входит в те же политики publisher_read и
-- publisher_lease, что и И-3; монолиту она не нужна (у него И-3), но
-- выдана и ему: реестр проверяется от его имени, как И-16.
--
-- Очистка опубликованных записей (И-12) и удаление записей организации
-- (И-13) остаются у монолита: это задания планировщика по всем исходящим
-- таблицам, а не данные модуля.
--
-- platform.bus_deliveries — строки потребителей сервиса (префикс
-- ingestion. — тот же, что у групп в deploy/staging/kafka-users.yaml).
-- alveola_dlq_writer (И-7) — запись отказа рядом с топиком *.dlq.v1.
--
-- alveola_ingestion — пользователь входа. Пароль и LOGIN задают
-- bootstrap.sql (dev, тесты) и managed.roles CloudNativePG (кластер).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_svc_ingestion') THEN
        CREATE ROLE alveola_svc_ingestion NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_ingestion_publisher') THEN
        CREATE ROLE alveola_ingestion_publisher NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_ingestion') THEN
        CREATE ROLE alveola_ingestion NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO alveola_ingestion', current_database());
END
$$;
-- +goose StatementEnd

GRANT alveola_svc_ingestion TO alveola_ingestion WITH INHERIT TRUE, SET FALSE;
GRANT alveola_ingestion_publisher TO alveola_ingestion WITH INHERIT FALSE, SET TRUE;
GRANT alveola_dlq_writer TO alveola_ingestion WITH INHERIT FALSE, SET TRUE;
GRANT alveola_svc_ingestion TO alveola WITH INHERIT TRUE, SET FALSE;
-- Монолиту роль не нужна (у него И-3), но реестр проверяется от его имени,
-- как у И-16.
GRANT alveola_ingestion_publisher TO alveola WITH INHERIT FALSE, SET TRUE;

GRANT USAGE ON SCHEMA ingestion, platform TO alveola_svc_ingestion;
GRANT USAGE ON SCHEMA ingestion TO alveola_ingestion_publisher;
GRANT SELECT, UPDATE (published_at, locked_until, attempts, last_error) ON ingestion.outbox TO alveola_ingestion_publisher;
ALTER POLICY publisher_read ON ingestion.outbox TO alveola_outbox_publisher, alveola_ingestion_publisher;
ALTER POLICY publisher_lease ON ingestion.outbox TO alveola_outbox_publisher, alveola_ingestion_publisher;

-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_app' AND table_schema = 'ingestion'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON ingestion.%I TO alveola_svc_ingestion', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname
        FROM pg_policies
        WHERE 'alveola_app' = ANY (roles) AND schemaname = 'ingestion'
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO alveola_app, alveola_svc_ingestion',
            r.policyname, r.schemaname, r.tablename);
    END LOOP;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON ALL TABLES IN SCHEMA ingestion FROM alveola_app;
REVOKE USAGE ON SCHEMA ingestion FROM alveola_app;

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.bus_deliveries TO alveola_svc_ingestion;
CREATE POLICY bus_deliveries_ingestion ON platform.bus_deliveries TO alveola_svc_ingestion
    USING (consumer LIKE 'ingestion.%') WITH CHECK (consumer LIKE 'ingestion.%');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DROP POLICY bus_deliveries_ingestion ON platform.bus_deliveries;
REVOKE ALL ON platform.bus_deliveries FROM alveola_svc_ingestion;
GRANT USAGE ON SCHEMA ingestion TO alveola_app;

-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    FOR r IN
        SELECT table_name, string_agg(privilege_type, ', ') AS privileges
        FROM information_schema.role_table_grants
        WHERE grantee = 'alveola_svc_ingestion' AND table_schema = 'ingestion'
        GROUP BY table_name
    LOOP
        EXECUTE format('GRANT %s ON ingestion.%I TO alveola_app', r.privileges, r.table_name);
    END LOOP;
    FOR r IN
        SELECT schemaname, tablename, policyname
        FROM pg_policies
        WHERE 'alveola_svc_ingestion' = ANY (roles)
    LOOP
        EXECUTE format('ALTER POLICY %I ON %I.%I TO alveola_app', r.policyname, r.schemaname, r.tablename);
    END LOOP;
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM alveola_ingestion', current_database());
END
$$;
-- +goose StatementEnd

ALTER POLICY publisher_lease ON ingestion.outbox TO alveola_outbox_publisher;
ALTER POLICY publisher_read ON ingestion.outbox TO alveola_outbox_publisher;
REVOKE ALL ON ingestion.outbox FROM alveola_ingestion_publisher;
REVOKE USAGE ON SCHEMA ingestion FROM alveola_ingestion_publisher;
REVOKE ALL ON ALL TABLES IN SCHEMA ingestion FROM alveola_svc_ingestion;
REVOKE USAGE ON SCHEMA ingestion, platform FROM alveola_svc_ingestion;
-- Роли не удаляются: они общие для кластера (шаблон тестов, вторая база
-- dev).
REVOKE alveola_ingestion_publisher FROM alveola;
REVOKE alveola_svc_ingestion FROM alveola;
REVOKE alveola_dlq_writer FROM alveola_ingestion;
REVOKE alveola_ingestion_publisher FROM alveola_ingestion;
REVOKE alveola_svc_ingestion FROM alveola_ingestion;
