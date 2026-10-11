-- +goose Up
-- R1.4.1 — перечень организаций консоли поддержки (FR-32, US-701;
-- tenant.proto ListTenants): строка И-6 реестра служебных доступов
-- (tenant-isolation.md, раздел 5) называет ListTenants среди операций
-- роли alveola_tenant_scanner, а перечню нужны название и дата создания
-- организации — метаданные, которые FR-32 показывает сотруднику
-- поддержки. Колонки добавляются к выданным R0.4.4 (tenant_id, status,
-- plan, trial_ends_at); индивидуальное расширение пределов, срок удаления
-- и прочее роли по-прежнему не видны, участники и данные организаций —
-- тем более (другие таблицы роли не выданы).

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

GRANT SELECT (name, created_at) ON tenants.tenants TO alveola_tenant_scanner;

-- +goose Down
REVOKE SELECT (name, created_at) ON tenants.tenants FROM alveola_tenant_scanner;
