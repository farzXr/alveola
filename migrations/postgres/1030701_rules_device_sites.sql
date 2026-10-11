-- +goose Up
-- R1.3.7 — текущая площадка устройства в схеме rules (FR-57; 10c,
-- lifecycle: «площадка открытых тревог обновляется»; сверка R0.10.6,
-- G2-32).
--
-- Правило устройства собственной площадки не имеет (FR-57: производные
-- сущности наследуют площадку устройства), а фильтр перечня правил и
-- область действия роли площадки опираются на effectiveSiteId — текущую
-- площадку устройства. Площадка устройства принадлежит схеме devices, и
-- межсхемный запрос запрещён (06-data-contracts.md, раздел 4.2): модуль
-- держит собственную проекцию, которую ведёт событие
-- device.binding.changed. changed_at — момент события: событие старее
-- записанного (повтор, переигранная история) проекцию не откатывает.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE rules.device_sites (
    tenant_id  uuid        NOT NULL,
    device_id  uuid        NOT NULL,
    -- NULL — устройство откреплено (нераспределённое, FR-10a); строка
    -- остаётся ради changed_at.
    site_id    uuid,
    changed_at timestamptz NOT NULL,
    -- Ключ — пара: устройство, перепривязанное в другую организацию,
    -- получает строку в ней, а строку прежней удаляет событие отвязки.
    CONSTRAINT device_sites_pkey PRIMARY KEY (tenant_id, device_id)
);

REVOKE ALL ON rules.device_sites FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON rules.device_sites TO alveola_app;

ALTER TABLE rules.device_sites ENABLE ROW LEVEL SECURITY;
ALTER TABLE rules.device_sites FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON rules.device_sites
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP TABLE rules.device_sites;
