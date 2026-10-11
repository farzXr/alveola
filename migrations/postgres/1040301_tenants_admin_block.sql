-- +goose Up
-- R1.4.3 — административная блокировка организации (FR-33, FR-33a,
-- US-703; tenant.proto BlockTenant, UnblockTenant; сверка R0.10.6, G2-9):
--
--   - status_reason — основание текущего статуса: BlockTenantRequest.reason
--     при блокировке сотрудником; GetTenant отдаёт его
--     (Tenant.status_reason). Пусто — основания нет;
--   - blocked_from_status — статус до блокировки: снятие блокировки
--     возвращает организацию туда, где она была, а не «в активную».
--     Приостановленная за неоплату и заблокированная организация после
--     снятия блокировки остаётся приостановленной (FR-33a: «и наоборот» —
--     снятие блокировки не заменяет оплату), ожидающая подтверждения
--     адреса — ожидающей.
--
-- Расширение существующей таблицы (00-conventions.md, раздел 10.2):
-- колонки без NOT NULL и без значения по умолчанию; ограничения — NOT
-- VALID, проверка — миграцией 1040302. Прежний слот синего-зелёного
-- развёртывания колонок не знает и BLOCKED_ADMIN не выставляет — для него
-- ограничение всегда выполнено.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE tenants.tenants ADD COLUMN status_reason text;
ALTER TABLE tenants.tenants ADD COLUMN blocked_from_status text;
-- Статус до блокировки известен ровно у заблокированной организации.
ALTER TABLE tenants.tenants ADD CONSTRAINT tenants_blocked_from_check
    CHECK ((status = 'BLOCKED_ADMIN') = (blocked_from_status IS NOT NULL)) NOT VALID;
ALTER TABLE tenants.tenants ADD CONSTRAINT tenants_blocked_from_status_check
    CHECK (blocked_from_status IN ('PENDING_VERIFICATION', 'TRIAL', 'ACTIVE', 'PENDING_PAYMENT',
                                   'SUSPENDED_NONPAYMENT')) NOT VALID;

-- +goose Down
ALTER TABLE tenants.tenants DROP CONSTRAINT tenants_blocked_from_status_check;
ALTER TABLE tenants.tenants DROP CONSTRAINT tenants_blocked_from_check;
ALTER TABLE tenants.tenants DROP COLUMN blocked_from_status;
ALTER TABLE tenants.tenants DROP COLUMN status_reason;
