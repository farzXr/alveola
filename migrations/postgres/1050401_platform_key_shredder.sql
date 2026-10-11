-- +goose Up
-- R1.5.4 — роль уничтожения ключей организаций alveola_key_shredder
-- (tenant-isolation.md, строка И-14; FR-47a, US-707).
--
-- Ключ организации (platform.tenant_keys, R0.8.1) шифрует её
-- персональные данные (FR-28c). Уничтожение ключа делает нечитаемыми
-- шифротексты везде, где они остались: в строках, которые сага удаления
-- не достала, и в резервных копиях. Рабочей роли изменение и удаление
-- ключей не выдано; удаление — эта роль и только с контекстом
-- организации (InSystemTenantTx), в одной транзакции с записью в журнал
-- аудита (роль alveola_audit_writer, SET LOCAL ROLE в той же транзакции).
--
-- Права — DELETE и чтение колонок организации и версии (DELETE …
-- RETURNING version: какие версии уничтожены — в запись журнала). Самих
-- обёрнутых ключей роль не читает.
--
-- Резервная копия базы содержит обёрнутые ключи: восстановление копии,
-- сделанной до уничтожения, вернуло бы их. Поэтому каждое уничтожение
-- сначала записывается в журнал уничтожений вне базы (объектное
-- хранилище, key-destructions/<организация>.json), а после
-- восстановления `alveola data replay-deletions` уничтожает ключи
-- повторно (deploy/staging/restore.sh, 13-runbook.md 4.42).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- Роль строки И-14. Роли общие для кластера (0020401_platform_roles.sql):
-- создаётся условно; без наследования, с правом SET ROLE.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_key_shredder') THEN
        CREATE ROLE alveola_key_shredder NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
END
$$;
-- +goose StatementEnd
GRANT alveola_key_shredder TO alveola WITH INHERIT FALSE, SET TRUE;

GRANT USAGE ON SCHEMA platform TO alveola_key_shredder;
GRANT SELECT (tenant_id, version), DELETE ON platform.tenant_keys TO alveola_key_shredder;

CREATE POLICY shredder_read ON platform.tenant_keys FOR SELECT TO alveola_key_shredder
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY shredder_delete ON platform.tenant_keys FOR DELETE TO alveola_key_shredder
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- +goose Down
DROP POLICY shredder_delete ON platform.tenant_keys;
DROP POLICY shredder_read ON platform.tenant_keys;
REVOKE ALL ON platform.tenant_keys FROM alveola_key_shredder;
REVOKE USAGE ON SCHEMA platform FROM alveola_key_shredder;
-- Роль не удаляется: она общая для кластера, и на неё ссылаются другие
-- базы (шаблон тестов, вторая база dev).
REVOKE alveola_key_shredder FROM alveola;
