-- +goose Up
-- R0.4.7 — приглашения в организацию tenants.invitations
-- (06-data-contracts.md, разделы 4.1, 4.1.1; tenant.proto, Invitation;
-- C4 L4 10e/08-membership-manager.puml) и служебный доступ приёма
-- приглашения по токену (tenant-isolation.md, строка И-5).
--
-- Токен приглашения не хранится: только его хеш SHA-256 (10e/08,
-- Invitation: «открытое значение существует только в письме»). Утечка
-- таблицы не даёт ни одного действующего токена.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE tenants.invitations (
    -- UUIDv7: порядок идентификаторов — порядок создания, по нему
    -- постраничный перечень приглашений (ListInvitations).
    invitation_id      uuid        PRIMARY KEY,
    tenant_id          uuid        NOT NULL REFERENCES tenants.tenants (tenant_id),
    -- Адрес приглашённого в нижнем регистре: сравнивается с адресом
    -- учётной записи при приёме и с адресами участников при приглашении.
    email              text        NOT NULL,
    -- alveola.common.v1.OrgRole и InvitationStatus без префикса.
    role               text        NOT NULL,
    -- Шестнадцатеричная запись SHA-256 токена (64 символа).
    token_hash         text        NOT NULL,
    -- Пригласивший — участник той же организации (составной ключ
    -- users_tenant_user_key): приглашение от имени участника чужой
    -- организации невыразимо.
    invited_by_user_id uuid        NOT NULL,
    status             text        NOT NULL,
    expires_at         timestamptz NOT NULL,
    accepted_at        timestamptz,
    CONSTRAINT invitations_token_hash_key UNIQUE (token_hash),
    CONSTRAINT invitations_invited_by_fkey FOREIGN KEY (tenant_id, invited_by_user_id)
        REFERENCES tenants.users (tenant_id, user_id),
    CONSTRAINT invitations_email_check CHECK (email = lower(email) AND btrim(email) <> ''),
    CONSTRAINT invitations_role_check CHECK (role IN ('OWNER', 'ADMIN', 'OPERATOR', 'VIEWER')),
    CONSTRAINT invitations_status_check CHECK (status IN ('PENDING', 'ACCEPTED', 'EXPIRED', 'REVOKED')),
    CONSTRAINT invitations_token_hash_check CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    -- Момент принятия есть ровно у принятого приглашения.
    CONSTRAINT invitations_accepted_check CHECK ((status = 'ACCEPTED') = (accepted_at IS NOT NULL))
);

-- Два действующих приглашения на один адрес в одной организации
-- исключены; повторное приглашение после отзыва, истечения или принятия
-- допустимо (06, раздел 4.1.1, индексы).
CREATE UNIQUE INDEX invitations_pending_email_key
    ON tenants.invitations (tenant_id, lower(email)) WHERE status = 'PENDING';

REVOKE ALL ON tenants.invitations FROM PUBLIC;
-- Удаления нет: приглашение меняет состояние (принято, отозвано,
-- истекло); строки удаляет сага удаления данных организации (FR-47, R1).
GRANT SELECT, INSERT, UPDATE ON tenants.invitations TO alveola_app;

ALTER TABLE tenants.invitations ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants.invitations FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON tenants.invitations
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- И-5 (tenant-isolation.md, раздел 5): принимающий приглашение ещё не
-- участник организации, контекста у него нет; приглашение находится по
-- хешу токена. Роль только ЧИТАЕТ и только колонки поиска — без адреса и
-- роли: приём продолжается в InTenantTx найденной организации под общей
-- политикой. Политика ограничена непросроченными действующими
-- приглашениями: роль не средство перечисления (TC-FR7-02).
GRANT USAGE ON SCHEMA tenants TO alveola_invitation_reader;
GRANT SELECT (invitation_id, tenant_id, token_hash, status, expires_at)
    ON tenants.invitations TO alveola_invitation_reader;
CREATE POLICY invitation_reader ON tenants.invitations
    FOR SELECT TO alveola_invitation_reader
    USING (expires_at > now() AND status = 'PENDING');

-- +goose Down
DROP POLICY invitation_reader ON tenants.invitations;
REVOKE SELECT (invitation_id, tenant_id, token_hash, status, expires_at)
    ON tenants.invitations FROM alveola_invitation_reader;
REVOKE USAGE ON SCHEMA tenants FROM alveola_invitation_reader;
DROP TABLE tenants.invitations;
