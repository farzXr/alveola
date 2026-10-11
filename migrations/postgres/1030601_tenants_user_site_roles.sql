-- +goose Up
-- R1.3.6 — роли на площадках tenants.user_site_roles (06-data-contracts.md,
-- разделы 4.1, 4.1.1; tenant.proto, SiteRoleGrant; BR-28, FR-55, FR-56,
-- FR-60; US-207, US-208) и участник без роли уровня организации.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- Участник может не иметь роли уровня организации: его область действия
-- — только площадки, на которых у него есть роли (FR-8: «организация
-- целиком либо перечень площадок»; 10e/04, emptyScopeRule). Расширение
-- схемы: прежний код NULL не пишет, CHECK по-прежнему перечисляет
-- допустимые роли (NULL условие CHECK не нарушает). Предупреждение
-- squawk ban-drop-not-null («прежние клиенты могут сломаться») здесь —
-- ровно та оговорка: прежний слот blue-green не читает NULL, поэтому роль
-- организации не снимают (none) до переключения слота (раздел 8 R1.3.6).
-- squawk-ignore ban-drop-not-null
ALTER TABLE tenants.users ALTER COLUMN org_role DROP NOT NULL;

CREATE TABLE tenants.user_site_roles (
    grant_id           uuid        PRIMARY KEY,
    tenant_id          uuid        NOT NULL,
    user_id            uuid        NOT NULL,
    site_id            uuid        NOT NULL,
    role               text        NOT NULL,
    granted_by_user_id uuid        NOT NULL,
    granted_at         timestamptz NOT NULL,
    -- Одна роль на пользователя и площадку: повторная выдача заменяет
    -- роль, а не добавляет вторую (10e/03, invariants, п. 3).
    CONSTRAINT user_site_roles_tenant_user_site_key UNIQUE (tenant_id, user_id, site_id),
    -- Перечисление, а не role <> 'OWNER': иначе проходила бы любая опечатка
    -- (06, раздел 4.1.1); OWNER на площадку не назначается (FR-60).
    CONSTRAINT user_site_roles_role_check CHECK (role IN ('ADMIN', 'OPERATOR', 'VIEWER')),
    -- Пользователь и площадка — одной организации: составные ключи
    -- ссылаются на users_tenant_user_key и sites_tenant_site_key. Каскад
    -- — страховка удаления данных организации (R1.5): прикладной код
    -- удаляет роли сам, чтобы записать удаление отношений в движке
    -- поключево (исключение участника, удаление площадки).
    CONSTRAINT user_site_roles_user_fkey FOREIGN KEY (tenant_id, user_id)
        REFERENCES tenants.users (tenant_id, user_id) ON DELETE CASCADE,
    CONSTRAINT user_site_roles_site_fkey FOREIGN KEY (tenant_id, site_id)
        REFERENCES tenants.sites (tenant_id, site_id) ON DELETE CASCADE
);

-- Перечень ролей площадки (listSiteRoles) и удаление площадки.
CREATE INDEX user_site_roles_site_idx ON tenants.user_site_roles (tenant_id, site_id, granted_at);

REVOKE ALL ON tenants.user_site_roles FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON tenants.user_site_roles TO alveola_app;

ALTER TABLE tenants.user_site_roles ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants.user_site_roles FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON tenants.user_site_roles
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP TABLE tenants.user_site_roles;
-- Участники без роли уровня организации получают наименьшую роль: иначе
-- NOT NULL не восстановить, а удалять участников откат не вправе.
UPDATE tenants.users SET org_role = 'VIEWER' WHERE org_role IS NULL;
ALTER TABLE tenants.users ALTER COLUMN org_role SET NOT NULL;
