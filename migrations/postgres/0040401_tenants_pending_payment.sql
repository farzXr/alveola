-- +goose Up
-- R0.4.4 — пробный период: статус PENDING_PAYMENT («ожидает оплаты»,
-- 14-pricing-model.md, раздел 3.1; FR-42) и служебный доступ задания
-- истечения пробного периода к реестру организаций (tenant-isolation.md,
-- строка И-6).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- Новое значение статуса — в реестре организаций и в его копии у
-- устройств (devices.tenant_status, И-4). Замена ограничений — NOT VALID
-- (без проверки строк под блокировкой изменения таблицы); проверка —
-- миграцией 0040402.
ALTER TABLE tenants.tenants DROP CONSTRAINT tenants_status_check;
ALTER TABLE tenants.tenants ADD CONSTRAINT tenants_status_check CHECK (status IN (
    'PENDING_VERIFICATION', 'TRIAL', 'ACTIVE', 'PENDING_PAYMENT', 'SUSPENDED_NONPAYMENT',
    'BLOCKED_ADMIN', 'PENDING_DELETION')) NOT VALID;

ALTER TABLE devices.devices DROP CONSTRAINT devices_tenant_status_check;
ALTER TABLE devices.devices ADD CONSTRAINT devices_tenant_status_check CHECK (tenant_status IN (
    'PENDING_VERIFICATION', 'TRIAL', 'ACTIVE', 'PENDING_PAYMENT', 'SUSPENDED_NONPAYMENT',
    'BLOCKED_ADMIN', 'PENDING_DELETION')) NOT VALID;

-- И-6 (tenant-isolation.md, раздел 5): задание по всем организациям
-- перебирает реестр, чтобы узнать, для каких выполнять работу. Роль
-- только ЧИТАЕТ и только четыре колонки (grace_started_at строки реестра
-- в модели данных нет — колонку добавит задача, которой она нужна, R3);
-- колоночный GRANT не обходит RLS, поэтому — отдельная политика чтения.
-- Сама работа выполняется дальше через InTenantTx каждой организации, под
-- общей политикой.
GRANT USAGE ON SCHEMA tenants TO alveola_tenant_scanner;
GRANT SELECT (tenant_id, status, plan, trial_ends_at) ON tenants.tenants TO alveola_tenant_scanner;
CREATE POLICY tenant_scanner_read ON tenants.tenants
    FOR SELECT TO alveola_tenant_scanner
    USING (true);

-- +goose Down
DROP POLICY tenant_scanner_read ON tenants.tenants;
REVOKE SELECT (tenant_id, status, plan, trial_ends_at) ON tenants.tenants FROM alveola_tenant_scanner;
REVOKE USAGE ON SCHEMA tenants FROM alveola_tenant_scanner;
ALTER TABLE devices.devices DROP CONSTRAINT devices_tenant_status_check;
ALTER TABLE devices.devices ADD CONSTRAINT devices_tenant_status_check CHECK (tenant_status IN (
    'PENDING_VERIFICATION', 'TRIAL', 'ACTIVE', 'SUSPENDED_NONPAYMENT',
    'BLOCKED_ADMIN', 'PENDING_DELETION'));
ALTER TABLE tenants.tenants DROP CONSTRAINT tenants_status_check;
ALTER TABLE tenants.tenants ADD CONSTRAINT tenants_status_check CHECK (status IN (
    'PENDING_VERIFICATION', 'TRIAL', 'ACTIVE', 'SUSPENDED_NONPAYMENT',
    'BLOCKED_ADMIN', 'PENDING_DELETION'));
