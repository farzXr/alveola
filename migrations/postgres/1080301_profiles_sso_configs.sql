-- +goose Up
-- R1.8.3 — настройки федерации корпоративного провайдера идентификации
-- организации profiles.sso_configs (FR-3, US-102; identity.proto,
-- SsoConfig; C4 L4 10g/05-sso-broker-config.puml, SSOConfig).
--
-- Строка — одна на организацию: в управляемом realm у организации один
-- провайдер с псевдонимом sso-<tenant_id>. Строки нет — федерация не
-- настраивалась (NOT_CONFIGURED).
--
-- Секрета клиента OIDC здесь НЕТ и не будет: он нужен только Keycloak и
-- хранится только в нём (регистрация провайдера административным API).
-- Утечка базы платформы не должна давать доступа к провайдерам клиентов.
--
-- Новая таблица: RLS ENABLE + FORCE и политика рабочей роли
-- (00-conventions.md, раздел 10.1); удаление данных организации — ролью
-- alveola_data_eraser (И-13, R1.5.3), как у profiles.profiles. Поиска
-- строки без контекста организации нет: организацию при входе даёт
-- псевдоним провайдера, и строка читается в её контексте.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE profiles.sso_configs (
    -- Ссылка на tenants.tenants — без внешнего ключа: схема другого
    -- владельца (06, раздел 4.1).
    tenant_id             uuid        PRIMARY KEY,
    -- Псевдоним провайдера в управляемом realm; вычисляется из
    -- организации, хранится ради уникальности и поиска в журналах.
    idp_alias             text        NOT NULL,
    -- OIDC, SAML (identity.proto, SsoProtocol).
    protocol              text        NOT NULL,
    -- Документ обнаружения OIDC либо метаданные SAML.
    metadata_url          text        NOT NULL,
    -- Идентификатор клиента платформы у провайдера OIDC; у SAML — NULL.
    client_id             text,
    -- Домены адресов, принимаемых от провайдера (T-27), в нижнем регистре.
    allowed_email_domains text[]      NOT NULL,
    enabled               boolean     NOT NULL,
    -- PENDING_VERIFICATION, ACTIVE, ERROR (identity.proto, SsoStatus).
    status                text        NOT NULL,
    -- Причина ERROR — текст отказа Keycloak без секретов.
    last_error            text,
    -- Первый допущенный вход через провайдера (переход в ACTIVE).
    verified_at           timestamptz,
    created_at            timestamptz NOT NULL,
    updated_at            timestamptz NOT NULL,
    CONSTRAINT sso_configs_idp_alias_key UNIQUE (idp_alias),
    CONSTRAINT sso_configs_idp_alias_check CHECK (idp_alias = 'sso-' || tenant_id::text),
    CONSTRAINT sso_configs_protocol_check CHECK (protocol IN ('OIDC', 'SAML')),
    CONSTRAINT sso_configs_client_id_check CHECK ((protocol = 'OIDC') = (client_id IS NOT NULL)),
    CONSTRAINT sso_configs_domains_check CHECK (cardinality(allowed_email_domains) BETWEEN 1 AND 20),
    CONSTRAINT sso_configs_status_check CHECK (status IN ('PENDING_VERIFICATION', 'ACTIVE', 'ERROR')),
    CONSTRAINT sso_configs_error_check CHECK ((status = 'ERROR') = (last_error IS NOT NULL)),
    CONSTRAINT sso_configs_verified_check CHECK (status <> 'ACTIVE' OR verified_at IS NOT NULL)
);

REVOKE ALL ON profiles.sso_configs FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON profiles.sso_configs TO alveola_app;

ALTER TABLE profiles.sso_configs ENABLE ROW LEVEL SECURITY;
ALTER TABLE profiles.sso_configs FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON profiles.sso_configs
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- И-13 tenant-isolation.md: удаление строк организации сагой удаления
-- данных (R1.5.3) — та же пара политик, что у profiles.profiles.
GRANT SELECT (tenant_id), DELETE ON profiles.sso_configs TO alveola_data_eraser;
CREATE POLICY eraser_read ON profiles.sso_configs FOR SELECT TO alveola_data_eraser
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY eraser_delete ON profiles.sso_configs FOR DELETE TO alveola_data_eraser
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP TABLE profiles.sso_configs;
