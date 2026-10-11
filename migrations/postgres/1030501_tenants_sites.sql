-- +goose Up
-- R1.3.5 — площадки tenants.sites (06-data-contracts.md, разделы 4.1,
-- 4.1.1; tenant.proto, Site; BR-28, FR-53, FR-59; US-206).
--
-- Новая таблица, а не изменение существующей: правило «расширение и
-- сжатие в разных выпусках» (00-conventions.md, раздел 10.2) к ней не
-- относится. Роли на площадках (tenants.user_site_roles) — R1.3.6:
-- их составной внешний ключ (tenant_id, site_id) ссылается на
-- sites_tenant_site_key ниже.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE tenants.sites (
    site_id     uuid        PRIMARY KEY,
    tenant_id   uuid        NOT NULL REFERENCES tenants.tenants (tenant_id),
    name        text        NOT NULL,
    description text,
    created_at  timestamptz NOT NULL,
    -- Архивация — первый шаг удаления (06, раздел 4.1.1, п. 2): площадка
    -- с archived_at не принимает новых ссылок (GetSite отвечает «не
    -- найдена»), пока модули опрашиваются на наличие ссылок.
    archived_at timestamptz,
    -- Цель составных внешних ключей ролей площадок (R1.3.6): роль нельзя
    -- выдать на площадку чужой организации.
    CONSTRAINT sites_tenant_site_key UNIQUE (tenant_id, site_id),
    CONSTRAINT sites_name_check CHECK (char_length(name) BETWEEN 1 AND 100 AND name = btrim(name)),
    CONSTRAINT sites_description_check CHECK (description IS NULL OR char_length(description) <= 500)
);

-- Имя уникально в организации среди неархивированных (06, раздел 4.1.1):
-- полный индекс навсегда занимал бы имя архивированной площадки.
CREATE UNIQUE INDEX sites_tenant_name_key ON tenants.sites (tenant_id, name) WHERE archived_at IS NULL;

REVOKE ALL ON tenants.sites FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON tenants.sites TO alveola_app;

ALTER TABLE tenants.sites ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants.sites FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON tenants.sites
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP TABLE tenants.sites;
