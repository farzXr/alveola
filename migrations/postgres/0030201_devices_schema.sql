-- +goose Up
-- R0.3.2 — схема devices и реестр устройств devices.devices
-- (06-data-contracts.md, разделы 4.1, 4.1.1–4.3; device_identity.proto,
-- сообщение Device; tenant-isolation.md, строка И-4; C4 L4
-- 10f/13-device-repository.puml).
--
-- Таблица создаётся сразу с полным набором колонок DEVICES из ER-модели,
-- включая денормализованные tenant_status и retention_days (И-4, Р-7) и
-- binding_generation (06, раздел 3.6). Таблицы DEVICE_CLAIMS и
-- DEVICE_CERTIFICATES создают задачи привязки по коду (R0.5.1) и
-- выпуска сертификатов (R1.1.x); политики И-1 (alveola_binder) и И-8
-- (alveola_liveness_seeder) — задачи R0.5.2 и R0.5.5.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE SCHEMA devices;
REVOKE ALL ON SCHEMA devices FROM PUBLIC;
GRANT USAGE ON SCHEMA devices TO alveola_app;

CREATE TABLE devices.devices (
    device_id                        uuid        PRIMARY KEY,
    -- NULL — устройство не привязано (06, раздел 2.1: сертификат
    -- выпускается до привязки). Ссылка на tenants.tenants и
    -- tenants.sites — без внешнего ключа: схемы разных владельцев
    -- (06, раздел 4.1.1).
    tenant_id                        uuid,
    site_id                          uuid,
    serial_number                    text        NOT NULL,
    room                             text,
    -- alveola.deviceidentity.v1.DeviceStatus без префикса.
    status                           text        NOT NULL,
    -- Статус организации, денормализованный из tenants.tenants (И-4):
    -- конвейер приёма проверяет его без межсхемного запроса. Обновляется
    -- потребителем tenant.status.changed.
    tenant_status                    text,
    -- Интервал передачи показаний: запрошенный и подтверждённый
    -- устройством (FR-18, FR-19; 06, раздел 1.1). Штатный — 30 с.
    -- Тип integer, а не bigint: значения ограничены CHECK диапазоном
    -- 10–3600, а в контракте поле int32.
    -- squawk-ignore prefer-bigint-over-int
    requested_telemetry_interval_sec integer     NOT NULL DEFAULT 30,
    -- squawk-ignore prefer-bigint-over-int
    reported_telemetry_interval_sec  integer,
    -- Монотонный счётчик привязок (06, раздел 3.6): по нему кэш
    -- разрешения устройства отвергает устаревшие записи.
    binding_generation               bigint      NOT NULL DEFAULT 0,
    -- Срок хранения показаний по тарифу организации на момент привязки
    -- (Р-7): источник колонки retention_days в ClickHouse. Тип — как у
    -- интервалов: int32 в контракте, значения ограничены CHECK.
    -- squawk-ignore prefer-bigint-over-int
    retention_days                   integer,
    provisioned_at                   timestamptz NOT NULL DEFAULT now(),
    bound_at                         timestamptz,
    unbound_at                       timestamptz,
    -- Серийный номер уникален: диагностический поиск поддержкой (FR-34)
    -- и привязка по серийному номеру (FR-14) находят ровно одно устройство.
    CONSTRAINT devices_serial_number_key UNIQUE (serial_number),
    CONSTRAINT devices_serial_number_check CHECK (btrim(serial_number) <> ''),
    CONSTRAINT devices_status_check CHECK (status IN ('PROVISIONED', 'BOUND', 'UNBOUND', 'BLOCKED')),
    CONSTRAINT devices_tenant_status_check CHECK (tenant_status IN (
        'PENDING_VERIFICATION', 'TRIAL', 'ACTIVE', 'SUSPENDED_NONPAYMENT',
        'BLOCKED_ADMIN', 'PENDING_DELETION')),
    -- Привязанное устройство и только оно имеет организацию.
    CONSTRAINT devices_binding_check CHECK ((status = 'BOUND') = (tenant_id IS NOT NULL)),
    -- У привязанного устройства есть всё, что нужно конвейеру приёма:
    -- без retention_days показание записалось бы со сроком 0 и удалилось
    -- при первом слиянии (06, раздел 3.2).
    CONSTRAINT devices_bound_fields_check CHECK (tenant_id IS NULL
        OR (tenant_status IS NOT NULL AND retention_days IS NOT NULL AND bound_at IS NOT NULL)),
    CONSTRAINT devices_site_check CHECK (site_id IS NULL OR tenant_id IS NOT NULL),
    CONSTRAINT devices_requested_interval_check CHECK (requested_telemetry_interval_sec BETWEEN 10 AND 3600),
    CONSTRAINT devices_reported_interval_check CHECK (reported_telemetry_interval_sec BETWEEN 10 AND 3600),
    CONSTRAINT devices_binding_generation_check CHECK (binding_generation >= 0),
    CONSTRAINT devices_retention_days_check CHECK (retention_days > 0)
);

-- Индексы — 06-data-contracts.md, раздел 4.1.1, «Индексы, обязательные к
-- созданию» (уникальный индекс серийного номера создан ограничением
-- devices_serial_number_key).
CREATE INDEX devices_tenant_site_idx ON devices.devices (tenant_id, site_id);
CREATE INDEX devices_unassigned_idx ON devices.devices (tenant_id) WHERE site_id IS NULL;

REVOKE ALL ON devices.devices FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON devices.devices TO alveola_app;

ALTER TABLE devices.devices ENABLE ROW LEVEL SECURITY;
ALTER TABLE devices.devices FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON devices.devices
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- И-4 (tenant-isolation.md, раздел 5): ResolveDevice разрешает
-- device_id → tenant_id без контекста организации — её как раз и нужно
-- определить. Колоночные GRANT не обходят RLS, поэтому нужна отдельная
-- политика чтения; изоляция обеспечивается перечнем колонок: роль не
-- видит ни метаданных (room, serial_number), ни истории привязки.
GRANT USAGE ON SCHEMA devices TO alveola_validator;
GRANT SELECT (device_id, tenant_id, site_id, status, binding_generation, tenant_status, retention_days)
    ON devices.devices TO alveola_validator;
CREATE POLICY validator_read ON devices.devices
    FOR SELECT TO alveola_validator
    USING (true);

-- Исходящая таблица модуля (R0.2.8): события непривязанного устройства
-- не имеют организации, поэтому tenant_id допускает NULL
-- (06-data-contracts.md, раздел 4.1.2).
SELECT platform.create_outbox('devices', tenant_nullable => true);

-- +goose Down
DROP TABLE devices.outbox;
DROP TABLE devices.devices;
DROP SCHEMA devices;
