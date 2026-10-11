-- +goose Up
-- R0.2.10 — очередь неразобранных сообщений platform.failed_messages
-- (06-data-contracts.md, разделы 3.8 и 4.1.2; tenant-isolation.md, строка
-- И-7; NFR-REL-2). На R0–R1 DLQ — таблица, на R2 — топики *.dlq; поля те
-- же, что у Avro-записи DeadLetterEnvelope.
--
-- Единственная таблица комплекта с tenant_id БЕЗ RLS: в ней лежат
-- сообщения, для которых организацию определить не удалось, — это и есть
-- причина отказа (TC-FR13-05). Компенсирующие меры И-7:
--   1. tenant_id допускает NULL;
--   2. запись — только роль alveola_dlq_writer и только INSERT; рабочая
--      роль таблицу не видит вовсе, роль записи её не читает;
--   3. полезная нагрузка хранится зашифрованной (AES-256-GCM, ключ
--      crypto.master_key, связанные данные — id строки);
--   4. срок хранения — 14 суток: старше удаляет функция
--      platform.purge_failed_messages() (вызов — периодическое задание
--      шины, platform/msgbus/inproc).
-- Чтение — роль поддержки (консоль поддержки, R1.4); до неё таблица
-- разбирается суперпользователем по плейбуку 13-runbook.md.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE platform.failed_messages (
    -- Не поле конверта: первичный ключ строки. Детерминирован (из
    -- потребителя и event_id), поэтому повторная запись того же отказа
    -- не создаёт второй строки.
    id                 uuid        PRIMARY KEY,
    -- Не поле конверта (в нём организация — заголовок tenant_id), но
    -- нужен колонкой: разбор и удаление данных организации (FR-47) по нему.
    tenant_id          uuid,
    original_topic     text        NOT NULL,
    -- В Kafka — партиция и смещение исходного сообщения. Внутри процесса
    -- партиций нет: 0 и номер доставки потребителю (delivery_seq). В
    -- Avro-схеме партиция — int; колонка bigint (squawk:
    -- prefer-bigint-over-int), значение по-прежнему 32-битное.
    original_partition bigint      NOT NULL,
    original_offset    bigint      NOT NULL,
    -- Ключ как есть, в байтах: не обязан быть валидной строкой UTF-8.
    original_key       bytea,
    -- Шифротекст исходного тела (platform/crypto, формат версии 1).
    original_payload   bytea       NOT NULL,
    -- Конверт исходного сообщения целиком (06, раздел 3.0): event_id,
    -- event_type, tenant_id, traceparent. Без него переигранное сообщение
    -- теряет идемпотентность и трассировку. Значения заголовков — строки.
    original_headers   jsonb       NOT NULL,
    failure_class      text        NOT NULL,
    -- Текст для человека; персональные данные и значения телеметрии сюда
    -- не помещаются.
    failure_message    text        NOT NULL,
    -- Выводится из failure_class, но хранится явно: оператор видит
    -- решение, а не воспроизводит классификацию.
    replayable         boolean     NOT NULL,
    -- Кто не смог обработать: у одного топика несколько потребителей.
    consumer_group     text        NOT NULL,
    failed_at          timestamptz NOT NULL,
    retry_count        bigint      NOT NULL DEFAULT 0,
    -- Единый перечень FailureClass (06, раздел 3.8).
    CONSTRAINT failed_messages_failure_class_check CHECK (failure_class IN (
        'UNKNOWN', 'SCHEMA_INVALID', 'DEVICE_UNKNOWN', 'DEVICE_UNBOUND', 'DEVICE_BLOCKED',
        'CERT_REVOKED', 'CERT_EXPIRED', 'TENANT_BLOCKED', 'TENANT_SUSPENDED',
        'RULE_SET_UNAVAILABLE', 'DOWNSTREAM_UNAVAILABLE', 'PERSIST_FAILED', 'OTHER')),
    CONSTRAINT failed_messages_retry_count_check CHECK (retry_count >= 0)
);

-- Разбор: по топику и потребителю за период; очистка — по failed_at.
CREATE INDEX failed_messages_topic_failed_idx ON platform.failed_messages (original_topic, consumer_group, failed_at);
CREATE INDEX failed_messages_failed_at_idx ON platform.failed_messages (failed_at);
CREATE INDEX failed_messages_tenant_idx ON platform.failed_messages (tenant_id) WHERE tenant_id IS NOT NULL;

REVOKE ALL ON platform.failed_messages FROM PUBLIC;
-- И-7: только вставка, без чтения.
GRANT USAGE ON SCHEMA platform TO alveola_dlq_writer;
GRANT INSERT ON platform.failed_messages TO alveola_dlq_writer;

-- Удаление по сроку хранения. SECURITY DEFINER: роль записи права DELETE
-- не получает — иначе она могла бы удалить любую строку, а не только
-- старше 14 суток. search_path закреплён, чтобы функция владельца не
-- разрешала имена через схемы вызывающего.
-- +goose StatementBegin
CREATE FUNCTION platform.purge_failed_messages() RETURNS bigint
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
    WITH deleted AS (
        DELETE FROM platform.failed_messages
        WHERE failed_at < now() - interval '14 days'
        RETURNING 1)
    SELECT count(*) FROM deleted;
$$;
-- +goose StatementEnd

-- EXECUTE у PUBLIC снят умолчанием 0020402_platform_schema.sql.
GRANT EXECUTE ON FUNCTION platform.purge_failed_messages() TO alveola_dlq_writer;

-- +goose Down
DROP FUNCTION platform.purge_failed_messages();
DROP TABLE platform.failed_messages;
REVOKE USAGE ON SCHEMA platform FROM alveola_dlq_writer;
