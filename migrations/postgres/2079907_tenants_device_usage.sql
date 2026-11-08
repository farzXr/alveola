-- +goose Up
-- R2.5.5: проекция закреплённых устройств в схеме tenants
-- (06-data-contracts.md, раздел 2, «Цикл вызовов при выделении»). Её ведёт
-- подписчик device.binding.changed модуля Tenant Management, и из неё
-- отчёт об использовании (FR-11) и число устройств площадки
-- (Site.device_count) считаются без вызова Device Identity.
--
-- Строка — устройство в организации: смена привязки пишет строку
-- организации до смены (отвязано) и строку организации после неё.
-- Изменение не старше записанного по паре (generation, changed_at) не
-- применяется. Внешний ключ на организацию с каскадом — удаление данных
-- организации (R1.5) убирает проекцию; событие после удаления подписчик
-- отбрасывает по нарушению этого ключа.
--
-- Засев — из devices.devices в той же миграции, с моментом засева: события
-- до него с тем же номером привязки строку не меняют, новые — продолжают.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE tenants.device_usage (
    tenant_id  uuid        NOT NULL REFERENCES tenants.tenants (tenant_id) ON DELETE CASCADE,
    device_id  uuid        NOT NULL,
    site_id    uuid,
    bound      boolean     NOT NULL,
    generation bigint      NOT NULL,
    changed_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, device_id)
);

CREATE INDEX device_usage_site_idx ON tenants.device_usage (tenant_id, site_id) WHERE bound;

REVOKE ALL ON tenants.device_usage FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON tenants.device_usage TO alveola_app;

ALTER TABLE tenants.device_usage ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants.device_usage FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON tenants.device_usage
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

INSERT INTO tenants.device_usage (tenant_id, device_id, site_id, bound, generation, changed_at)
SELECT d.tenant_id, d.device_id, d.site_id, true, d.binding_generation, now()
FROM devices.devices d
WHERE d.tenant_id IS NOT NULL
  AND EXISTS (SELECT 1 FROM tenants.tenants t WHERE t.tenant_id = d.tenant_id);

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP TABLE tenants.device_usage;
