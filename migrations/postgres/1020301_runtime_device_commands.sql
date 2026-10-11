-- +goose Up
-- R1.2.3 — асинхронные команды устройствам (FR-19, FR-19a, US-309;
-- device_runtime.proto, Command; C4 L4 10h/07, 10h/08):
-- runtime.device_commands. Хранилище — PostgreSQL, а не Redis: команда —
-- намерение оператора, из потока событий она не восстанавливается и
-- обязана пережить перезапуск пода и утрату хранилища состояний
-- (10h, «Сквозные артефакты»; TC-FR19-02). Схема runtime — модуля Device
-- Runtime (0050501_runtime_outbox.sql: «команды устройствам лягут в эту
-- же схему»), а не devices: в схему devices пишет Device Identity
-- (06-data-contracts.md, раздел 4.2).
--
-- Таблица организации: tenant_id, RLS (ENABLE и FORCE) с общей политикой
-- рабочей роли. Строка И-8 реестра служебных доступов расширена: роль
-- засева индекса обхода читает устройства с недоставленными командами всех
-- организаций — три колонки — для засева отметок после утраты Redis.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE runtime.device_commands (
    command_id             uuid        PRIMARY KEY,
    tenant_id              uuid        NOT NULL,
    -- Ссылка без внешнего ключа: устройства — в схеме devices другого
    -- модуля (06, раздел 4.1.1); принадлежность организации проверяется
    -- портом реестра до записи.
    device_id              uuid        NOT NULL,
    -- CommandKind .proto без префикса; исполнитель есть только у
    -- SET_TELEMETRY_INTERVAL.
    kind                   text        NOT NULL,
    -- CommandState .proto без префикса.
    state                  text        NOT NULL,
    -- Интервал ограничен CHECK (FR-18), переполнение невозможно.
    -- squawk-ignore prefer-bigint-over-int
    telemetry_interval_sec integer,
    failure_reason         text,
    -- Actor: тип (USER, PLATFORM_OPERATOR, SYSTEM) и идентификатор.
    requested_by_type      text        NOT NULL,
    requested_by_id        text,
    -- Ключ идемпотентности постановки: повтор возвращает ту же команду.
    idempotency_key        text,
    created_at             timestamptz NOT NULL,
    published_at           timestamptz,
    applied_at             timestamptz,
    expires_at             timestamptz NOT NULL,
    updated_at             timestamptz NOT NULL,
    CONSTRAINT device_commands_kind_check CHECK (kind IN ('SET_TELEMETRY_INTERVAL')),
    CONSTRAINT device_commands_state_check CHECK (state IN ('ACCEPTED', 'PUBLISHED', 'APPLIED', 'FAILED', 'EXPIRED')),
    CONSTRAINT device_commands_interval_check CHECK (
        (kind = 'SET_TELEMETRY_INTERVAL') = (telemetry_interval_sec IS NOT NULL)
        AND telemetry_interval_sec BETWEEN 10 AND 3600),
    CONSTRAINT device_commands_actor_check CHECK (requested_by_type IN ('USER', 'PLATFORM_OPERATOR', 'SYSTEM')),
    CONSTRAINT device_commands_text_check CHECK (
        (failure_reason IS NULL OR length(failure_reason) <= 200)
        AND (idempotency_key IS NULL OR length(idempotency_key) <= 128)),
    CONSTRAINT device_commands_expiry_check CHECK (expires_at > created_at)
);

-- Перечень команд устройства (новые первыми) и повтор по ключу.
CREATE INDEX device_commands_device_idx ON runtime.device_commands (tenant_id, device_id, command_id DESC);
CREATE UNIQUE INDEX device_commands_idempotency_key ON runtime.device_commands (tenant_id, device_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL;
-- Недоставленные команды — доставка при подключении и засев отметок.
CREATE INDEX device_commands_pending_idx ON runtime.device_commands (device_id)
    WHERE state IN ('ACCEPTED', 'PUBLISHED');

REVOKE ALL ON runtime.device_commands FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON runtime.device_commands TO alveola_app;
ALTER TABLE runtime.device_commands ENABLE ROW LEVEL SECURITY;
ALTER TABLE runtime.device_commands FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON runtime.device_commands
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- И-8: засев отметок недоставленных команд вместе с индексом обхода —
-- только идентификатор устройства, состояние и срок, без организации и
-- полезной нагрузки.
GRANT USAGE ON SCHEMA runtime TO alveola_liveness_seeder;
GRANT SELECT (device_id, state, expires_at) ON runtime.device_commands TO alveola_liveness_seeder;
CREATE POLICY liveness_seed ON runtime.device_commands
    FOR SELECT TO alveola_liveness_seeder
    USING (state = 'ACCEPTED');

-- +goose Down
DROP TABLE runtime.device_commands;
REVOKE USAGE ON SCHEMA runtime FROM alveola_liveness_seeder;
