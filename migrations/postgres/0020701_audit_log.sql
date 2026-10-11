-- +goose Up
-- R0.2.7 — журнал административных действий audit.audit_log
-- (06-data-contracts.md, разделы 4.1–4.3; NFR-AUD-1, BR-19; C4 L4
-- 10j/08-audit-repository.puml).
--
-- Неизменяемость обеспечена трижды:
--   1. правами: роли выданы только INSERT (запись) и SELECT (чтение);
--      UPDATE, DELETE и TRUNCATE отозваны, в том числе у владельца;
--   2. триггером на строку BEFORE UPDATE OR DELETE — на случай
--      суперпользователя и ошибочной выдачи прав будущей миграцией;
--   3. триггером на оператор BEFORE TRUNCATE: отзыв UPDATE и DELETE не
--      мешает опустошению таблицы, а триггер на строку при TRUNCATE не
--      срабатывает.
-- Журнал действий внутри организации (ACTIVITY_LOG, FR-35a) — отдельная
-- таблица задачи R2.7.1: у неё иные источник записи, права чтения и срок
-- хранения (06-data-contracts.md, раздел 4.2).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE SCHEMA audit;
REVOKE ALL ON SCHEMA audit FROM PUBLIC;
GRANT USAGE ON SCHEMA audit TO alveola_app, alveola_audit_writer, alveola_audit_reader;

-- Поля — AUDIT_LOG из ER-модели (06-data-contracts.md, раздел 4.1).
-- tenant_id без внешнего ключа: журнал переживает удаление организации
-- (BR-20), а NULL означает действие уровня платформы. Персональные данные
-- — только в шифротекстах (ключ организации, crypto-shredding при
-- удалении); свободного текста нет: reason_code из закрытого перечня.
CREATE TABLE audit.audit_log (
    audit_id                uuid        PRIMARY KEY,
    tenant_id               uuid,
    tenant_name_ciphertext  bytea,
    actor_type              text        NOT NULL,
    actor_id                text        NOT NULL,
    action                  text        NOT NULL,
    target_type             text        NOT NULL,
    target_id               text        NOT NULL,
    reason_code             text        NOT NULL,
    before_state_ciphertext jsonb,
    after_state_ciphertext  jsonb,
    phase                   text        NOT NULL,
    correlation_id          uuid,
    outcome                 text,
    occurred_at             timestamptz NOT NULL DEFAULT now(),
    -- Значения перечислений — как в alveola.common.v1.ActorType и
    -- alveola.admin.v1.ActionPhase/ActionOutcome без префикса
    -- (00-conventions.md, раздел 6).
    CONSTRAINT audit_log_actor_type_check
        CHECK (actor_type IN ('PLATFORM_OPERATOR', 'USER', 'SYSTEM')),
    CONSTRAINT audit_log_phase_check
        CHECK (phase IN ('SINGLE', 'BEGIN', 'COMPLETE')),
    CONSTRAINT audit_log_outcome_check
        CHECK (outcome IN ('SUCCEEDED', 'FAILED')),
    -- Двухфазная запись: у записи начала исхода ещё нет, у остальных он
    -- обязателен; начало и завершение связаны correlation_id.
    CONSTRAINT audit_log_outcome_by_phase_check
        CHECK ((phase = 'BEGIN') = (outcome IS NULL)),
    CONSTRAINT audit_log_correlation_check
        CHECK (phase = 'SINGLE' OR correlation_id IS NOT NULL)
);

-- Запросы журнала: по организации и периоду, по оператору и периоду
-- (QueryAdminLog), связь начала и завершения операции.
CREATE INDEX audit_log_tenant_occurred_idx ON audit.audit_log (tenant_id, occurred_at);
CREATE INDEX audit_log_actor_occurred_idx ON audit.audit_log (actor_type, actor_id, occurred_at);
CREATE INDEX audit_log_correlation_idx ON audit.audit_log (correlation_id) WHERE correlation_id IS NOT NULL;

REVOKE ALL ON audit.audit_log FROM PUBLIC;
-- Рабочая роль читает записи своей организации (TC-FR35-03).
GRANT SELECT ON audit.audit_log TO alveola_app;
-- Запись — только INSERT, без SELECT: компоненту, который пишет журнал,
-- не нужно читать его поперёк организаций.
GRANT INSERT ON audit.audit_log TO alveola_audit_writer;
-- И-9: чтение поперёк организаций — только SELECT.
GRANT SELECT ON audit.audit_log TO alveola_audit_reader;
-- Владелец таблицы сам отказывается от изменения, удаления и
-- опустошения: «право, которого нет, нельзя применить даже намеренно».
REVOKE UPDATE, DELETE, TRUNCATE ON audit.audit_log FROM alveola_owner;

ALTER TABLE audit.audit_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit.audit_log FORCE ROW LEVEL SECURITY;

-- Рабочей роли выдан только SELECT, поэтому и политика — только на
-- чтение; WITH CHECK не нужен: вставлять рабочая роль не может по правам.
CREATE POLICY tenant_isolation ON audit.audit_log
    FOR SELECT TO alveola_app
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- И-9 (tenant-isolation.md, раздел 5): журнал читается поперёк
-- организаций, а записи уровня платформы (tenant_id IS NULL) видит
-- только эта роль.
CREATE POLICY operator_read ON audit.audit_log
    FOR SELECT TO alveola_audit_reader
    USING (true);

-- Запись: оператор платформы действует вне контекста организации, а
-- записи уровня платформы организации не имеют, поэтому WITH CHECK (true).
-- Без этой политики FORCE ROW LEVEL SECURITY отвергал бы любую вставку.
CREATE POLICY writer_insert ON audit.audit_log
    FOR INSERT TO alveola_audit_writer
    WITH CHECK (true);

-- +goose StatementBegin
CREATE FUNCTION audit.deny_modification() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append-only: % запрещён', TG_OP;
END
$$;
-- +goose StatementEnd

-- FOR EACH ROW обязателен: триггер на оператор срабатывал бы и на DELETE,
-- не затронувший ни одной строки (10j/08-audit-repository.puml).
CREATE TRIGGER audit_immutable
    BEFORE UPDATE OR DELETE ON audit.audit_log
    FOR EACH ROW EXECUTE FUNCTION audit.deny_modification();

CREATE TRIGGER audit_no_truncate
    BEFORE TRUNCATE ON audit.audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION audit.deny_modification();

-- +goose Down
-- Откат не удаляет журнал: это уничтожило бы его целиком, без следа в
-- нём самом (NFR-AUD-1). Вывод из эксплуатации — отдельная операция,
-- выполняемая вручную, вне миграций.
-- +goose StatementBegin
DO $$
BEGIN
    RAISE EXCEPTION 'журнал аудита не удаляется откатом миграции (NFR-AUD-1)';
END
$$;
-- +goose StatementEnd
