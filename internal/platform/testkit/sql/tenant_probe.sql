-- Таблица-образец для проверок изоляции (R0.2.4, R0.2.6). Существует
-- ТОЛЬКО в базах тестов: testkit создаёт её в шаблоне после миграций.
--
-- Это и есть шаблон защиты таблицы организации (tenant-isolation.md,
-- раздел 3), который повторяет миграция каждой такой таблицы:
--   1. права выдаются рабочей роли alveola_app, а не пользователю;
--   2. ENABLE и FORCE ROW LEVEL SECURITY;
--   3. политика tenant_isolation FOR ALL TO alveola_app с USING и
--      WITH CHECK по NULLIF(current_setting('app.tenant_id', true), '').
--
-- tenant_id допускает NULL, как devices.devices до привязки: на таких
-- строках проверяется, что политики служебных ролей не наследуются
-- рабочей ролью (00-conventions.md, раздел 10.1).
--
-- scripts/mutate-isolation.sh применяет к этому файлу и к миграциям
-- мутации (снятие ENABLE, FORCE, NULLIF) и ожидает падения набора
-- изоляции; формулировки ниже должны оставаться узнаваемыми для него.

CREATE SCHEMA testkit;
REVOKE ALL ON SCHEMA testkit FROM PUBLIC;
GRANT USAGE ON SCHEMA testkit TO alveola_app;

CREATE TABLE testkit.tenant_probe (
    probe_id   uuid PRIMARY KEY,
    tenant_id  uuid,
    payload    text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX tenant_probe_tenant_id_idx ON testkit.tenant_probe (tenant_id);

GRANT SELECT, INSERT, UPDATE, DELETE ON testkit.tenant_probe TO alveola_app;

ALTER TABLE testkit.tenant_probe ENABLE ROW LEVEL SECURITY;
ALTER TABLE testkit.tenant_probe FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON testkit.tenant_probe
    FOR ALL TO alveola_app
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
