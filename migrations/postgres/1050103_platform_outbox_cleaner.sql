-- +goose Up
-- R1.5.1 — роль очистки опубликованных записей исходящих таблиц
-- alveola_outbox_cleaner (tenant-isolation.md, строка И-12; сверка R0.10.6,
-- G6-04; C4 L4 10e/05: «очистка старых записей — отдельное задание
-- Scheduler»).
--
-- Рабочая роль в исходящую таблицу только вставляет, публикатор (И-3) —
-- читает и отмечает; удалять не может никто. Задание очистки работает по
-- всем организациям сразу, без контекста организации, поэтому ему нужна
-- служебная роль. Роль отдельная, а не право публикатора: публикатор
-- работает и в отдельных процессах (alveola outbox-publisher), которым
-- удаление ни к чему.
--
-- Права роли — минимальные: удалить и прочитать для отбора только
-- идентификатор и момент публикации; политика пропускает только
-- опубликованные записи — неопубликованную запись (её ещё ждёт
-- публикатор) роль не видит и не удаляет. Тело записи (payload, в нём
-- бывают персональные данные) роли недоступно.
--
-- Новые исходящие таблицы получают те же права: функция
-- platform.create_outbox заменяется версией, вызывающей
-- platform.grant_outbox_cleaner (тело — прежнее, 0020801_platform_outbox.sql).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- Роль строки И-12. Роли общие для кластера (0020401_platform_roles.sql):
-- создаётся условно; без наследования, с правом SET ROLE.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_outbox_cleaner') THEN
        CREATE ROLE alveola_outbox_cleaner NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
END
$$;
-- +goose StatementEnd
GRANT alveola_outbox_cleaner TO alveola WITH INHERIT FALSE, SET TRUE;

-- Права очистки на исходящую таблицу схемы target_schema.
-- +goose StatementBegin
CREATE FUNCTION platform.grant_outbox_cleaner(target_schema name)
RETURNS void
LANGUAGE plpgsql
AS $$
DECLARE
    t text := format('%I.outbox', target_schema);
BEGIN
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO alveola_outbox_cleaner', target_schema);
    EXECUTE format('GRANT SELECT (id, published_at), DELETE ON %s TO alveola_outbox_cleaner', t);
    -- DELETE ... WHERE проверяет строки и по USING политик чтения
    -- (00-conventions.md, раздел 10.3): нужны обе политики.
    EXECUTE format('CREATE POLICY cleaner_read ON %s FOR SELECT TO alveola_outbox_cleaner USING (published_at IS NOT NULL)', t);
    EXECUTE format('CREATE POLICY cleaner_delete ON %s FOR DELETE TO alveola_outbox_cleaner USING (published_at IS NOT NULL)', t);
END
$$;
-- +goose StatementEnd

SELECT platform.grant_outbox_cleaner('tenants');
SELECT platform.grant_outbox_cleaner('devices');
SELECT platform.grant_outbox_cleaner('rules');
SELECT platform.grant_outbox_cleaner('ingestion');
SELECT platform.grant_outbox_cleaner('runtime');

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION platform.create_outbox(target_schema name, tenant_nullable boolean DEFAULT false)
RETURNS void
LANGUAGE plpgsql
AS $$
DECLARE
    t text := format('%I.outbox', target_schema);
BEGIN
    EXECUTE format($f$
        CREATE TABLE %s (
            id           uuid        PRIMARY KEY,
            tenant_id    uuid        %s,
            relation_key text        NOT NULL,
            seq          bigint      GENERATED ALWAYS AS IDENTITY,
            kind         text        NOT NULL,
            op           text,
            priority     smallint    NOT NULL DEFAULT 0,
            topic        text,
            event_type   text,
            payload      jsonb       NOT NULL,
            traceparent  text,
            created_at   timestamptz NOT NULL,
            published_at timestamptz,
            locked_until timestamptz,
            attempts     integer     NOT NULL DEFAULT 0,
            last_error   text,
            CONSTRAINT outbox_kind_check CHECK (kind IN ('DOMAIN_EVENT', 'RELATION')),
            CONSTRAINT outbox_op_check CHECK ((kind = 'RELATION') = (op IS NOT NULL)
                                              AND (op IS NULL OR op IN ('WRITE', 'DELETE'))),
            CONSTRAINT outbox_event_check CHECK (kind <> 'DOMAIN_EVENT'
                                                 OR (topic IS NOT NULL AND event_type IS NOT NULL)),
            CONSTRAINT outbox_relation_key_check CHECK (relation_key <> '')
        )$f$, t, CASE WHEN tenant_nullable THEN '' ELSE 'NOT NULL' END);

    EXECUTE format('CREATE INDEX outbox_pending_idx ON %s (priority DESC, relation_key, seq) WHERE published_at IS NULL', t);
    EXECUTE format('CREATE INDEX outbox_pending_key_idx ON %s (relation_key, seq) WHERE published_at IS NULL', t);
    -- Очистка опубликованных записей по сроку хранения (R1.5.1): у
    -- существующих таблиц индекс строит 1050104_outbox_published_idx.sql.
    EXECUTE format('CREATE INDEX outbox_published_idx ON %s (published_at) WHERE published_at IS NOT NULL', t);

    EXECUTE format('REVOKE ALL ON %s FROM PUBLIC', t);
    EXECUTE format('GRANT INSERT ON %s TO alveola_app', t);
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO alveola_outbox_publisher', target_schema);
    EXECUTE format('GRANT SELECT, UPDATE (published_at, locked_until, attempts, last_error) ON %s TO alveola_outbox_publisher', t);

    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', t);

    EXECUTE format($f$CREATE POLICY tenant_isolation ON %s
        FOR ALL TO alveola_app
        USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
        WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);

    EXECUTE format('CREATE POLICY publisher_read ON %s FOR SELECT TO alveola_outbox_publisher USING (true)', t);
    EXECUTE format('CREATE POLICY publisher_lease ON %s FOR UPDATE TO alveola_outbox_publisher USING (true) WITH CHECK (true)', t);

    -- И-12: очистка опубликованных записей (R1.5.1).
    PERFORM platform.grant_outbox_cleaner(target_schema);
END
$$;
-- +goose StatementEnd

-- +goose Down
-- Прежняя версия функции (0020801_platform_outbox.sql).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION platform.create_outbox(target_schema name, tenant_nullable boolean DEFAULT false)
RETURNS void
LANGUAGE plpgsql
AS $$
DECLARE
    t text := format('%I.outbox', target_schema);
BEGIN
    EXECUTE format($f$
        CREATE TABLE %s (
            id           uuid        PRIMARY KEY,
            tenant_id    uuid        %s,
            relation_key text        NOT NULL,
            seq          bigint      GENERATED ALWAYS AS IDENTITY,
            kind         text        NOT NULL,
            op           text,
            priority     smallint    NOT NULL DEFAULT 0,
            topic        text,
            event_type   text,
            payload      jsonb       NOT NULL,
            traceparent  text,
            created_at   timestamptz NOT NULL,
            published_at timestamptz,
            locked_until timestamptz,
            attempts     integer     NOT NULL DEFAULT 0,
            last_error   text,
            CONSTRAINT outbox_kind_check CHECK (kind IN ('DOMAIN_EVENT', 'RELATION')),
            CONSTRAINT outbox_op_check CHECK ((kind = 'RELATION') = (op IS NOT NULL)
                                              AND (op IS NULL OR op IN ('WRITE', 'DELETE'))),
            CONSTRAINT outbox_event_check CHECK (kind <> 'DOMAIN_EVENT'
                                                 OR (topic IS NOT NULL AND event_type IS NOT NULL)),
            CONSTRAINT outbox_relation_key_check CHECK (relation_key <> '')
        )$f$, t, CASE WHEN tenant_nullable THEN '' ELSE 'NOT NULL' END);
    EXECUTE format('CREATE INDEX outbox_pending_idx ON %s (priority DESC, relation_key, seq) WHERE published_at IS NULL', t);
    EXECUTE format('CREATE INDEX outbox_pending_key_idx ON %s (relation_key, seq) WHERE published_at IS NULL', t);
    EXECUTE format('REVOKE ALL ON %s FROM PUBLIC', t);
    EXECUTE format('GRANT INSERT ON %s TO alveola_app', t);
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO alveola_outbox_publisher', target_schema);
    EXECUTE format('GRANT SELECT, UPDATE (published_at, locked_until, attempts, last_error) ON %s TO alveola_outbox_publisher', t);
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($f$CREATE POLICY tenant_isolation ON %s
        FOR ALL TO alveola_app
        USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
        WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    EXECUTE format('CREATE POLICY publisher_read ON %s FOR SELECT TO alveola_outbox_publisher USING (true)', t);
    EXECUTE format('CREATE POLICY publisher_lease ON %s FOR UPDATE TO alveola_outbox_publisher USING (true) WITH CHECK (true)', t);
END
$$;
-- +goose StatementEnd
-- +goose StatementBegin
DO $$
DECLARE
    s name;
BEGIN
    FOREACH s IN ARRAY ARRAY['tenants', 'devices', 'rules', 'ingestion', 'runtime']::name[] LOOP
        EXECUTE format('DROP POLICY cleaner_delete ON %I.outbox', s);
        EXECUTE format('DROP POLICY cleaner_read ON %I.outbox', s);
        EXECUTE format('REVOKE ALL ON %I.outbox FROM alveola_outbox_cleaner', s);
        EXECUTE format('REVOKE USAGE ON SCHEMA %I FROM alveola_outbox_cleaner', s);
    END LOOP;
END
$$;
-- +goose StatementEnd
DROP FUNCTION platform.grant_outbox_cleaner(name);
-- Роль не удаляется: она общая для кластера, и на неё ссылаются другие
-- базы (шаблон тестов, вторая база dev).
REVOKE alveola_outbox_cleaner FROM alveola;
