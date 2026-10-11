-- +goose Up
-- R0.4.3 — участники организации tenants.users (06-data-contracts.md,
-- разделы 4.1, 4.2; tenant.proto, Membership; C4 L4
-- 10e/08-membership-manager.puml, 10e/12-repository.puml) и пробный
-- период, начинающийся с подтверждения адреса владельца (FR-5,
-- 14-pricing-model.md, раздел 3.1).
--
-- Таблица создаётся с полным набором колонок USERS: приглашение,
-- изменение роли, исключение и защита последнего Owner (R0.4.7–R0.4.9)
-- добавляют поведение, а не колонки.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE tenants.users (
    -- Идентификатор пользователя платформы совпадает с идентификатором
    -- учётной записи Keycloak (sub токена, 00-conventions.md, раздел 9).
    -- Первичный ключ — пользователь, а не пара с организацией: токен несёт
    -- одну организацию (claim tenant_id), то есть пользователь состоит
    -- ровно в одной (06, раздел 4.1: USERS.user_id PK).
    user_id        uuid        PRIMARY KEY,
    tenant_id      uuid        NOT NULL REFERENCES tenants.tenants (tenant_id),
    -- Субъект у провайдера (sub; у федерированного пользователя — тот же
    -- sub управляемой области). Ключ связи с учётной записью — он, а не
    -- почта: почта меняется (10g/02, subjectIsKey).
    idp_subject_id text        NOT NULL,
    -- Почта в нижнем регистре (сравнение при приглашении, R0.4.7). NULL —
    -- после исключения: исключение — анонимизация (10e/08,
    -- anonymizationRule).
    email          text,
    display_name   text,
    -- alveola.common.v1.OrgRole и MembershipStatus без префикса.
    org_role       text        NOT NULL,
    status         text        NOT NULL,
    joined_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT users_idp_subject_id_key UNIQUE (idp_subject_id),
    -- Цель составных внешних ключей ролей площадок (10e/12,
    -- compositeKeys, R1): роль нельзя выдать участнику чужой организации.
    CONSTRAINT users_tenant_user_key UNIQUE (tenant_id, user_id),
    CONSTRAINT users_org_role_check CHECK (org_role IN ('OWNER', 'ADMIN', 'OPERATOR', 'VIEWER')),
    CONSTRAINT users_status_check CHECK (status IN ('INVITED', 'ACTIVE', 'REMOVED')),
    CONSTRAINT users_email_check CHECK (email = lower(email)),
    -- Почта есть у каждого, кроме исключённого (анонимизированного).
    CONSTRAINT users_email_present_check CHECK (status = 'REMOVED' OR email IS NOT NULL)
);

-- Владельцы и роли организации: правило последнего Owner (R0.4.9,
-- SELECT … FOR UPDATE по владельцам) и перечень участников.
CREATE INDEX users_tenant_role_idx ON tenants.users (tenant_id, org_role) WHERE status = 'ACTIVE';

REVOKE ALL ON tenants.users FROM PUBLIC;
-- Удаления строк нет: исключение — анонимизация (UPDATE), строка
-- удаляется только сагой удаления данных организации (FR-47, R1).
GRANT SELECT, INSERT, UPDATE ON tenants.users TO alveola_app;

ALTER TABLE tenants.users ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants.users FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON tenants.users
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- Пробный период начинается с подтверждения адреса владельца, а не с
-- регистрации: у организации в PENDING_VERIFICATION окончания пробного
-- периода ещё нет. Прежнее ограничение требовало его у любого пробного
-- тарифа. Замена — NOT VALID без проверки существующих строк под
-- блокировкой; проверка — следующей миграцией (0040302).
ALTER TABLE tenants.tenants DROP CONSTRAINT tenants_trial_ends_check;
ALTER TABLE tenants.tenants ADD CONSTRAINT tenants_trial_ends_check
    CHECK (plan <> 'TRIAL' OR status = 'PENDING_VERIFICATION' OR trial_ends_at IS NOT NULL) NOT VALID;

-- +goose Down
ALTER TABLE tenants.tenants DROP CONSTRAINT tenants_trial_ends_check;
ALTER TABLE tenants.tenants ADD CONSTRAINT tenants_trial_ends_check
    CHECK (plan <> 'TRIAL' OR trial_ends_at IS NOT NULL);
DROP TABLE tenants.users;
