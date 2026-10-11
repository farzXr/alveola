-- +goose Up
-- R1.5.2 — заявки организации на выгрузку и удаление данных
-- tenants.data_requests (06-data-contracts.md, раздел 4.1, DATA_REQUESTS;
-- tenant.proto, DataRequest; C4 L4 10e/11-data-request-manager.puml;
-- FR-46, FR-47, FR-48, NFR-COMPL-1).
--
-- Владелец записи — Tenant Management, исполнитель — Scheduler (10k/07):
-- заявка создаётся вместе с событием tenant.data-request.created в
-- tenants.outbox, по событию планировщик ставит задание в свою очередь.
--
-- Внешнего ключа на tenants.tenants нет намеренно: заявка на удаление
-- переживает удаление организации (10e/11, survivesDeletionRule; FR-48 —
-- состояние исполнения должно оставаться наблюдаемым и подтверждаемым).
-- Персональных данных в строке нет, кроме идентификатора заявителя,
-- который при удалении обезличивается (NULL).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE tenants.data_requests (
    request_id           uuid        PRIMARY KEY,
    tenant_id            uuid        NOT NULL,
    -- alveola.tenant.v1.DataRequestKind без префикса.
    kind                 text        NOT NULL,
    -- alveola.tenant.v1.DataRequestStatus без префикса.
    status               text        NOT NULL,
    requested_by_user_id uuid,
    -- Адрес архива выгрузки в объектном хранилище (s3://бакет/ключ), а не
    -- ссылка: подписанную ссылку с коротким сроком выдаёт Gateway при
    -- чтении, и в базе (и её резервных копиях) действующей ссылки нет.
    export_uri           text,
    -- До какого момента архив хранится; после — состояние COMPLETED и
    -- объект удаляется (задание export-expiry планировщика).
    export_expires_at    timestamptz,
    failure_reason       text,
    requested_at         timestamptz NOT NULL,
    -- requested_at + 30 дней (NFR-COMPL-1): хранится явно — по нему
    -- наблюдатель сроков ищет заявки под угрозой (10e/11, DataRequest).
    due_at               timestamptz NOT NULL,
    completed_at         timestamptz,
    updated_at           timestamptz NOT NULL,
    CONSTRAINT data_requests_kind_check CHECK (kind IN ('EXPORT', 'DELETION')),
    CONSTRAINT data_requests_status_check
        CHECK (status IN ('PENDING', 'IN_PROGRESS', 'READY', 'COMPLETED', 'FAILED')),
    -- Готовность бывает только у выгрузки и только с архивом и его сроком.
    CONSTRAINT data_requests_ready_check
        CHECK (status <> 'READY' OR (kind = 'EXPORT' AND export_uri IS NOT NULL AND export_expires_at IS NOT NULL)),
    CONSTRAINT data_requests_due_check CHECK (due_at > requested_at)
);

-- Одна исполняемая заявка каждого вида на организацию: повторный запрос
-- возвращает исполняемую, а не ставит вторую (10e/11).
CREATE UNIQUE INDEX data_requests_active_key ON tenants.data_requests (tenant_id, kind)
    WHERE status IN ('PENDING', 'IN_PROGRESS');
-- Перечень заявок организации, новые первыми (listDataRequests):
-- идентификатор — UUIDv7, его порядок — порядок подачи.
CREATE INDEX data_requests_tenant_idx ON tenants.data_requests (tenant_id, request_id DESC);
-- Наблюдатель сроков и истечение архивов — по незавершённым заявкам всех
-- организаций.
CREATE INDEX data_requests_open_idx ON tenants.data_requests (status, due_at)
    WHERE status IN ('PENDING', 'IN_PROGRESS', 'READY');

REVOKE ALL ON tenants.data_requests FROM PUBLIC;
-- Удалять заявки рабочей роли незачем: запись заявки не удаляется даже
-- вместе с данными организации (FR-48).
GRANT SELECT, INSERT, UPDATE ON tenants.data_requests TO alveola_app;

ALTER TABLE tenants.data_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants.data_requests FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON tenants.data_requests
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- И-6 (tenant-isolation.md, раздел 5: «Deadline Monitor»): планировщик
-- перебирает незавершённые заявки всех организаций — наблюдатель сроков
-- (10k/08), подхват заявок без задания и истечение архивов. Роль читает
-- только колонки состояния и сроков; заявителя и адреса архива не видит.
-- Сама работа по заявке — дальше в транзакции её организации.
GRANT SELECT (request_id, tenant_id, kind, status, requested_at, due_at, export_expires_at)
    ON tenants.data_requests TO alveola_tenant_scanner;
CREATE POLICY tenant_scanner_read ON tenants.data_requests
    FOR SELECT TO alveola_tenant_scanner
    USING (true);

-- +goose Down
DROP TABLE tenants.data_requests;
