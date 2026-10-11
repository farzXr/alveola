-- +goose Up
-- R0.5.2 — политики роли привязки alveola_binder на devices.devices и
-- права на коды привязки (tenant-isolation.md, строка И-1; FR-14;
-- C4 L4 10f/08-binding-manager.puml).
--
-- До привязки tenant_id IS NULL, поэтому под общей политикой
-- tenant_isolation строка устройства невидима, и привязка невозможна в
-- принципе. Роль привязки видит непривязанные устройства и присваивает
-- им ТОЛЬКО организацию контекста транзакции (InSystemTenantTx).
--
-- Политика разбита на две, а не записана одной «FOR SELECT, UPDATE»,
-- как в строке И-1 реестра: UPDATE с условием WHERE требует права чтения,
-- и PostgreSQL проверяет НОВУЮ строку ещё и по USING политик SELECT. При
-- USING (tenant_id IS NULL) привязанная строка этой проверки не проходит,
-- и привязка невозможна (42501; доказано тестом
-- TestInSystemTenantTx_BinderAssignsOnlyContextTenant, R0.2.4). Поэтому
-- чтение разрешено для непривязанных строк и строк организации
-- контекста (так же роль считает занятое пределом устройств), изменение —
-- только непривязанных, новая строка — только с организацией контекста.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- Колоночные права: роль не видит ни площадки, ни помещения, ни статуса
-- организации чужих устройств — только то, что нужно найти устройство по
-- серийному номеру, сосчитать привязанные и записать привязку.
GRANT SELECT (device_id, tenant_id, serial_number, status, binding_generation) ON devices.devices TO alveola_binder;
GRANT UPDATE (tenant_id, status, tenant_status, retention_days, room, bound_at, binding_generation)
    ON devices.devices TO alveola_binder;

CREATE POLICY binder_read ON devices.devices
    FOR SELECT TO alveola_binder
    USING (tenant_id IS NULL OR tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY binder_bind ON devices.devices
    FOR UPDATE TO alveola_binder
    USING (tenant_id IS NULL)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- Код привязки: сверка и погашение при привязке, счётчик неуспешных
-- попыток (R0.5.3). Изменение — только колонок кода и счётчика.
GRANT SELECT ON devices.device_claims TO alveola_binder;
GRANT UPDATE (claim_code_hmac, failed_attempts, locked_until) ON devices.device_claims TO alveola_binder;

-- +goose Down
REVOKE SELECT, UPDATE ON devices.device_claims FROM alveola_binder;
DROP POLICY binder_bind ON devices.devices;
DROP POLICY binder_read ON devices.devices;
REVOKE SELECT, UPDATE ON devices.devices FROM alveola_binder;
