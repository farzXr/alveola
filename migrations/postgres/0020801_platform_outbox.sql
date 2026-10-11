-- +goose Up
-- R0.2.8 — шаблон исходящей таблицы outbox (06-data-contracts.md,
-- раздел 4.1.2; transactional-outbox.puml; tenant-isolation.md, строка И-3).
--
-- Таблица outbox есть у КАЖДОЙ схемы, владелец которой публикует события
-- или отношения (tenants, devices, rules): запись в чужую схему запрещена
-- (06-data-contracts.md, раздел 4.2). Структура у всех одинаковая, поэтому
-- она задана один раз — функцией platform.create_outbox, — а миграция
-- модуля вызывает её после создания своей схемы:
--
--     SELECT platform.create_outbox('rules');
--     SELECT platform.create_outbox('devices', tenant_nullable => true);
--
-- Копия DDL в каждой миграции модуля разошлась бы при первой правке, а
-- пакет platform/outbox рассчитывает на одинаковые колонки во всех схемах.
-- Изменение структуры — новой миграцией: новая версия функции плюс ALTER
-- уже созданных таблиц (схема «расширение — сжатие»).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- Колонки — 06-data-contracts.md, раздел 4.1.2, плюс заголовки конверта
-- (06-data-contracts.md, раздел 3.0; 00-conventions.md, раздел 11.1):
--   id            — event_id (UUIDv7, задаёт писатель);
--   relation_key  — область упорядочивания: ключ кортежа отношения либо
--                   ключ партиционирования события («tenant_id:device_id»);
--   seq           — монотонный номер; порядок ВНУТРИ relation_key;
--   kind, op      — DOMAIN_EVENT либо RELATION; op (WRITE, DELETE) — только
--                   у отношений;
--   topic, event_type — топик (06-data-contracts.md, раздел 3) и тип
--                   события; обязательны у доменного события;
--   traceparent   — W3C Trace Context для сквозного трейса через шину;
--   created_at    — момент записи в той же транзакции, что и доменное
--                   изменение, — он же occurred_at конверта;
--   locked_until, attempts, last_error — аренда записи публикатором.
--
-- Владелец функции — alveola_owner; EXECUTE у PUBLIC снят умолчанием
-- 0020402_platform_schema.sql, поэтому вызвать её может только миграция.
-- +goose StatementBegin
CREATE FUNCTION platform.create_outbox(target_schema name, tenant_nullable boolean DEFAULT false)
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

    -- Выборка публикатора: неопубликованные по приоритету, внутри ключа
    -- по seq (06-data-contracts.md, раздел 4.1.2). Частичный индекс не
    -- растёт вместе с историей опубликованных записей.
    EXECUTE format('CREATE INDEX outbox_pending_idx ON %s (priority DESC, relation_key, seq) WHERE published_at IS NULL', t);
    -- Проверка «у записи нет неопубликованной предшественницы того же
    -- ключа» (голова очереди ключа) — поиск по relation_key.
    EXECUTE format('CREATE INDEX outbox_pending_key_idx ON %s (relation_key, seq) WHERE published_at IS NULL', t);

    EXECUTE format('REVOKE ALL ON %s FROM PUBLIC', t);
    -- Рабочая роль только добавляет записи (Writer.Enqueue в транзакции
    -- доменного изменения); читать и публиковать ей нечего.
    EXECUTE format('GRANT INSERT ON %s TO alveola_app', t);
    -- И-3: публикатор читает записи всех организаций и меняет только
    -- колонки аренды и отметки. locked_until в перечне реестра
    -- (tenant-isolation.md, раздел 5) пропущен, но без него аренда из
    -- transactional-outbox.puml невыполнима.
    EXECUTE format('GRANT USAGE ON SCHEMA %I TO alveola_outbox_publisher', target_schema);
    EXECUTE format('GRANT SELECT, UPDATE (published_at, locked_until, attempts, last_error) ON %s TO alveola_outbox_publisher', t);

    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', t);

    EXECUTE format($f$CREATE POLICY tenant_isolation ON %s
        FOR ALL TO alveola_app
        USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
        WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)$f$, t);

    -- И-3: под общей политикой публикатор видит нуль строк, и события не
    -- публикуются никогда. Отдельные политики на чтение и на изменение:
    -- UPDATE ... WHERE проверяет строки и по USING политик чтения
    -- (00-conventions.md, раздел 10.3).
    EXECUTE format('CREATE POLICY publisher_read ON %s FOR SELECT TO alveola_outbox_publisher USING (true)', t);
    EXECUTE format('CREATE POLICY publisher_lease ON %s FOR UPDATE TO alveola_outbox_publisher USING (true) WITH CHECK (true)', t);
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION platform.create_outbox(name, boolean);
