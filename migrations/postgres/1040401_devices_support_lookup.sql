-- +goose Up
-- R1.4.4 — поиск устройства по серийному номеру консолью поддержки
-- (FR-34a, US-704; device_identity.proto FindDeviceBySerial) — строка И-2
-- реестра служебных доступов (tenant-isolation.md, раздел 5): роль
-- alveola_platform_admin получает третью функцию SECURITY DEFINER рядом
-- с devices.unbind и devices.rebind.
--
-- Почему функция, а не политика чтения для роли. Поиск идёт поперёк
-- организаций (обратившийся называет номер с корпуса, а не организацию),
-- а показать нужно ровно состояние устройства для диагностики: функция
-- возвращает фиксированный перечень колонок — без помещения (room —
-- данные объекта клиента, 10j/03) и без кода привязки (T-77: код
-- передаётся владельцу вне канала поддержки; в выдаче нет даже его
-- имитовставки), но с моментом снятия блокировки попыток привязки
-- (devices.device_claims.locked_until). Политика с колоночными правами
-- открыла бы роли и перебор всех устройств.
--
-- Функция выполняется от владельца схемы (alveola_owner): строки
-- devices.devices ей видны по политике definer_read (R0.5.4), а
-- device_claims — без RLS.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
CREATE FUNCTION devices.find_by_serial(p_serial text)
RETURNS TABLE (
    device_id          uuid,
    tenant_id          uuid,
    site_id            uuid,
    serial_number      text,
    status             text,
    binding_generation bigint,
    provisioned_at     timestamptz,
    bound_at           timestamptz,
    unbound_at         timestamptz,
    claim_locked_until timestamptz
)
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
    SELECT d.device_id, d.tenant_id, d.site_id, d.serial_number, d.status, d.binding_generation,
           d.provisioned_at, d.bound_at, d.unbound_at, c.locked_until
    FROM devices.devices d
    LEFT JOIN devices.device_claims c ON c.device_id = d.device_id
    WHERE d.serial_number = btrim(p_serial);
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION devices.find_by_serial(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION devices.find_by_serial(text) TO alveola_platform_admin;

-- +goose Down
DROP FUNCTION devices.find_by_serial(text);
