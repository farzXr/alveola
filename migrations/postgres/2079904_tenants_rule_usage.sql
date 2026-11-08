-- +goose Up
-- R2.5.4: проекция правил в схеме tenants (06-data-contracts.md, раздел 2,
-- «Цикл вызовов при выделении»; раздел 3.7f). Её ведёт подписчик
-- rules.changed модуля Tenant Management, и из неё отчёт об использовании
-- считает занятое правилами (FR-11) без вызова Monitoring & Rules.
--
-- Строка на правило, удалённое — с отметкой: опоздавшее событие создания не
-- вернёт удалённое правило (changed_at не старше записанного). Внешний
-- ключ на организацию с каскадом — удаление данных организации (R1.5)
-- убирает проекцию вместе со строкой tenants.tenants; событие, пришедшее
-- после удаления, подписчик отбрасывает по нарушению этого ключа.
--
-- Засев — из rules.rules в той же миграции: проекция начинает работу
-- согласованной, а события после выката её только продолжают.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE tenants.rule_usage (
    tenant_id  uuid        NOT NULL REFERENCES tenants.tenants (tenant_id) ON DELETE CASCADE,
    rule_id    uuid        NOT NULL,
    -- Устройство правила устройства; NULL у правила площадки.
    device_id  uuid,
    deleted    boolean     NOT NULL DEFAULT false,
    changed_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, rule_id)
);

CREATE INDEX rule_usage_device_idx ON tenants.rule_usage (tenant_id, device_id) WHERE NOT deleted;

REVOKE ALL ON tenants.rule_usage FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON tenants.rule_usage TO alveola_app;

ALTER TABLE tenants.rule_usage ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants.rule_usage FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON tenants.rule_usage
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

INSERT INTO tenants.rule_usage (tenant_id, rule_id, device_id, deleted, changed_at)
SELECT r.tenant_id, r.rule_id, r.device_id, r.deleted_at IS NOT NULL, r.updated_at
FROM rules.rules r
WHERE EXISTS (SELECT 1 FROM tenants.tenants t WHERE t.tenant_id = r.tenant_id);

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP TABLE tenants.rule_usage;
