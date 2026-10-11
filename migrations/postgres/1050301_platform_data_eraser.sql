-- +goose Up
-- R1.5.3 — роль удаления данных организации alveola_data_eraser
-- (tenant-isolation.md, строка И-13; FR-47, FR-48a; C4 L4
-- 10k/07-data-request-executor.puml).
--
-- Рабочей роли удаление строк организации не выдано почти нигде: модули
-- архивируют, отзывают и обезличивают, но не удаляют (журналы, ссылки
-- журнала доставки). Удаление данных организации по её требованию — иная
-- операция: строки исчезают. Она выполняется отдельной ролью и только с
-- установленным контекстом организации (InSystemTenantTx): политика
-- пропускает строки ровно одной организации — той, чья заявка
-- исполняется.
--
-- Права роли — DELETE и чтение колонки организации (DELETE … WHERE
-- tenant_id = … читает её и проверяет строки по USING политик чтения,
-- 00-conventions.md, раздел 10.3). Ни вставки, ни изменения, ни чтения
-- содержимого строк.
--
-- Исходящие таблицы модулей — опубликованные записи организации:
-- неопубликованное доменное событие ещё ждёт публикатор (событие отвязки
-- устройства обязано дойти до отзыва сертификата), а по колонке
-- published_at шаг саги узнаёт, что ждать больше нечего. Исключение —
-- неопубликованные записи RELATION, не взятые публикатором (locked_until
-- истёк или пуст): отношения удаляемой организации не нужны никому, а
-- опубликованные после шага authz, они вернули бы её кортежи в движок
-- авторизации. При встроенном движке их не публикует никто (публикатор
-- отношений не развёрнут) — без удаления шаг ждал бы вечно.
--
-- platform.failed_messages — без RLS (И-7, сообщения без организации):
-- роль получает те же права, а организация — в условии запроса.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- Роль строки И-13. Роли общие для кластера (0020401_platform_roles.sql):
-- создаётся условно; без наследования, с правом SET ROLE.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_data_eraser') THEN
        CREATE ROLE alveola_data_eraser NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
END
$$;
-- +goose StatementEnd
GRANT alveola_data_eraser TO alveola WITH INHERIT FALSE, SET TRUE;

GRANT USAGE ON SCHEMA tenants, rules, notifications, profiles, runtime, devices, ingestion, platform TO alveola_data_eraser;

-- Таблицы организации: удаление строк своей организации.
-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY[
        'tenants.tenants', 'tenants.users', 'tenants.invitations', 'tenants.sites', 'tenants.user_site_roles',
        'rules.rules', 'rules.alerts', 'rules.rule_eval_state', 'rules.device_sites',
        'notifications.notification_deliveries', 'notifications.contact_channels', 'notifications.alert_progress',
        'profiles.profiles', 'runtime.device_commands'] LOOP
        EXECUTE format('GRANT SELECT (tenant_id), DELETE ON %s TO alveola_data_eraser', t);
        EXECUTE format($f$CREATE POLICY eraser_read ON %s FOR SELECT TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
        EXECUTE format($f$CREATE POLICY eraser_delete ON %s FOR DELETE TO alveola_data_eraser
            USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    END LOOP;
END
$$;
-- +goose StatementEnd

-- Исходящие таблицы: роль видит записи своей организации (по
-- неопубликованным шаг ждёт), удаляет — опубликованные и не взятые
-- публикатором записи RELATION. Новые
-- исходящие таблицы получают те же права: функция platform.create_outbox
-- заменяется версией, вызывающей platform.grant_outbox_eraser (тело —
-- версии 1050103_platform_outbox_cleaner.sql).
-- +goose StatementBegin
CREATE FUNCTION platform.grant_outbox_eraser(target_schema name)
RETURNS void
LANGUAGE plpgsql
AS $$
DECLARE
    t text := format('%I.outbox', target_schema);
BEGIN
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO alveola_data_eraser', target_schema);
    EXECUTE format('GRANT SELECT (tenant_id, kind, published_at, locked_until), DELETE ON %s TO alveola_data_eraser', t);
    EXECUTE format($f$CREATE POLICY eraser_read ON %s FOR SELECT TO alveola_data_eraser
        USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);
    EXECUTE format($f$CREATE POLICY eraser_delete ON %s FOR DELETE TO alveola_data_eraser
        USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid
               AND (published_at IS NOT NULL
                    OR (kind = 'RELATION' AND (locked_until IS NULL OR locked_until < now()))))$f$, t);
END
$$;
-- +goose StatementEnd

SELECT platform.grant_outbox_eraser('tenants');
SELECT platform.grant_outbox_eraser('devices');
SELECT platform.grant_outbox_eraser('rules');
SELECT platform.grant_outbox_eraser('ingestion');
SELECT platform.grant_outbox_eraser('runtime');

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
    -- И-13: удаление опубликованных записей организации (R1.5.3).
    PERFORM platform.grant_outbox_eraser(target_schema);
END
$$;
-- +goose StatementEnd

GRANT SELECT (tenant_id), DELETE ON platform.failed_messages TO alveola_data_eraser;

-- +goose Down
-- Версия функции создания исходящей таблицы из 1050103_platform_outbox_cleaner.sql.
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
REVOKE ALL ON platform.failed_messages FROM alveola_data_eraser;
-- +goose StatementBegin
DO $$
DECLARE
    t text;
BEGIN
    FOREACH t IN ARRAY ARRAY[
        'tenants.tenants', 'tenants.users', 'tenants.invitations', 'tenants.sites', 'tenants.user_site_roles',
        'rules.rules', 'rules.alerts', 'rules.rule_eval_state', 'rules.device_sites',
        'notifications.notification_deliveries', 'notifications.contact_channels', 'notifications.alert_progress',
        'profiles.profiles', 'runtime.device_commands',
        'tenants.outbox', 'devices.outbox', 'rules.outbox', 'ingestion.outbox', 'runtime.outbox'] LOOP
        EXECUTE format('DROP POLICY eraser_delete ON %s', t);
        EXECUTE format('DROP POLICY eraser_read ON %s', t);
        EXECUTE format('REVOKE ALL ON %s FROM alveola_data_eraser', t);
    END LOOP;
END
$$;
-- +goose StatementEnd
DROP FUNCTION platform.grant_outbox_eraser(name);
REVOKE USAGE ON SCHEMA tenants, rules, notifications, profiles, runtime, devices, ingestion, platform FROM alveola_data_eraser;
-- Роль не удаляется: она общая для кластера, и на неё ссылаются другие
-- базы (шаблон тестов, вторая база dev).
REVOKE alveola_data_eraser FROM alveola;
