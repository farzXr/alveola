-- +goose Up
-- R0.4.3 — схема profiles и профили пользователей profiles.profiles
-- (06-data-contracts.md, раздел 4.2; identity.proto, Profile; C4 L4
-- 10g/07-profile-repository.puml).
--
-- Профиль — проекция учётной записи Keycloak, а не мастер-запись: при
-- расхождении выигрывает провайдер (10g/03, projectionRule). Создаётся
-- при первом входе пользователя организации (just-in-time, 10g/03,
-- jitRule) и обновляется при каждом.
--
-- В схеме НЕТ и не может быть колонок password, password_hash, salt,
-- mfa_secret, failed_login_attempts, recovery_token (10g/07,
-- forbiddenColumns; NFR-SEC-4): учётные данные — только у провайдера.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE SCHEMA profiles;
REVOKE ALL ON SCHEMA profiles FROM PUBLIC;
GRANT USAGE ON SCHEMA profiles TO alveola_app;

CREATE TABLE profiles.profiles (
    -- Совпадает с идентификатором учётной записи Keycloak (sub).
    user_id        uuid        PRIMARY KEY,
    -- Ссылка на tenants.tenants — без внешнего ключа: схема другого
    -- владельца (06, раздел 4.1).
    tenant_id      uuid        NOT NULL,
    idp_subject_id text        NOT NULL,
    -- NULL — после обезличивания (10g/07, anonymizeRule): строка
    -- сохраняется, на идентификатор ссылается журнал аудита.
    email          text,
    -- Подтверждение адреса выполняет провайдер; профиль с
    -- неподтверждённой почтой в число получателей оповещений не попадает
    -- (10g/02, verifiedRule).
    email_verified boolean     NOT NULL DEFAULT false,
    display_name   text,
    -- ACTIVE, DISABLED, ANONYMIZED (10g/03, ProfileStatus).
    status         text        NOT NULL,
    anonymized_at  timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    -- Когда профиль последний раз сверен с утверждениями токена.
    synced_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT profiles_idp_subject_id_key UNIQUE (idp_subject_id),
    CONSTRAINT profiles_status_check CHECK (status IN ('ACTIVE', 'DISABLED', 'ANONYMIZED')),
    CONSTRAINT profiles_anonymized_check CHECK ((status = 'ANONYMIZED') = (anonymized_at IS NOT NULL)),
    CONSTRAINT profiles_email_check CHECK (email = lower(email))
);

REVOKE ALL ON profiles.profiles FROM PUBLIC;
-- Удаления нет: обезличивание — UPDATE; удаление строк — сага удаления
-- данных организации (FR-47, R1).
GRANT SELECT, INSERT, UPDATE ON profiles.profiles TO alveola_app;

ALTER TABLE profiles.profiles ENABLE ROW LEVEL SECURITY;
ALTER TABLE profiles.profiles FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON profiles.profiles
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP TABLE profiles.profiles;
DROP SCHEMA profiles;
