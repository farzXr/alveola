-- +goose Up
-- R0.3.1 — схема tenants и реестр организаций tenants.tenants
-- (06-data-contracts.md, разделы 4.1–4.3; tenant.proto, сообщение Tenant;
-- C4 L4 10e/12-repository.puml).
--
-- Таблица создаётся сразу с полным набором колонок TENANTS из ER-модели:
-- следующие задачи (регистрация R0.4.3, пробный период R0.4.4,
-- переопределение лимитов R1/R3) добавляют поведение, а не колонки.
-- Остальные таблицы схемы (USERS, INVITATIONS, SUBSCRIPTIONS, SITES, …)
-- создают задачи, которым они нужны.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE SCHEMA tenants;
REVOKE ALL ON SCHEMA tenants FROM PUBLIC;
GRANT USAGE ON SCHEMA tenants TO alveola_app;

CREATE TABLE tenants.tenants (
    tenant_id             uuid        PRIMARY KEY,
    name                  text        NOT NULL,
    -- Значения перечислений — alveola.common.v1.Plan и
    -- alveola.tenant.v1.TenantStatus без префикса (00-conventions.md,
    -- раздел 6).
    plan                  text        NOT NULL,
    status                text        NOT NULL,
    -- Индивидуальное расширение лимитов (CustomLimitOverride, FR-45,
    -- 14-pricing-model.md, раздел 4): объект с полями device_limit,
    -- rules_per_device_limit, user_limit, history_retention_days,
    -- site_limit, reason_code, granted_by, expires_at. Отсутствующее поле
    -- означает «не переопределено» (10e/07-quota-service.puml).
    custom_limit_override jsonb,
    trial_ends_at         timestamptz,
    created_at            timestamptz NOT NULL DEFAULT now(),
    -- Заполняется при переходе в PENDING_DELETION (BR-20, 30 дней).
    deletion_scheduled_at timestamptz,
    CONSTRAINT tenants_name_check CHECK (btrim(name) <> ''),
    CONSTRAINT tenants_plan_check CHECK (plan IN ('TRIAL', 'BASIC', 'PRO', 'ENTERPRISE')),
    CONSTRAINT tenants_status_check CHECK (status IN (
        'PENDING_VERIFICATION', 'TRIAL', 'ACTIVE', 'SUSPENDED_NONPAYMENT',
        'BLOCKED_ADMIN', 'PENDING_DELETION')),
    -- Пробный тариф без даты окончания не может истечь (FR-42): задание
    -- истечения (R0.4.4) его бы никогда не выбрало.
    CONSTRAINT tenants_trial_ends_check CHECK (plan <> 'TRIAL' OR trial_ends_at IS NOT NULL),
    CONSTRAINT tenants_deletion_check CHECK ((status = 'PENDING_DELETION') = (deletion_scheduled_at IS NOT NULL)),
    CONSTRAINT tenants_override_check CHECK (custom_limit_override IS NULL
                                             OR jsonb_typeof(custom_limit_override) = 'object')
);

REVOKE ALL ON tenants.tenants FROM PUBLIC;
-- Удаления строк нет: данные организации удаляются сагой удаления
-- (FR-47, R1), и право выдаёт её задача.
GRANT SELECT, INSERT, UPDATE ON tenants.tenants TO alveola_app;

ALTER TABLE tenants.tenants ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants.tenants FORCE ROW LEVEL SECURITY;

-- Организация видит только свою строку. Создание организации выполняется
-- в транзакции с контекстом создаваемой организации (InTenantTx с её
-- новым tenant_id), поэтому WITH CHECK пропускает вставку без служебной
-- роли.
CREATE POLICY tenant_isolation ON tenants.tenants
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- Исходящая таблица модуля (06-data-contracts.md, раздел 4.1.2; R0.2.8):
-- события организации и отношения движка авторизации.
SELECT platform.create_outbox('tenants');

-- +goose Down
DROP TABLE tenants.outbox;
DROP TABLE tenants.tenants;
DROP SCHEMA tenants;
