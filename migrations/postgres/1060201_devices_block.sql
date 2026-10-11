-- +goose Up
-- R1.6.2 — блокировка скомпрометированного устройства функцией
-- devices.block (tenant-isolation.md, строка И-2; T-18c; контракт
-- revokeDeviceCertificateByReason: «причина compromised переводит
-- устройство в состояние blocked»). Организация отозвала сертификат
-- устройства с причиной COMPROMISED — Device Identity, получив событие
-- device.certificate.revoked, снимает устройство с организации и
-- переводит его в BLOCKED: у скомпрометированного устройства может быть
-- похищен и заводской ключ, и устройство не должно ни оставаться в
-- организации, ни быть привязанным заново (привязка ищет только
-- PROVISIONED и UNBOUND), ни проходить первичный выпуск (выпуск отказывает
-- BLOCKED, R1.1.3).
--
-- Как и devices.unbind (R0.5.4): смена tenant_id → NULL не проходит
-- WITH CHECK общей политики, поэтому — функция SECURITY DEFINER с
-- правом выполнения только у alveola_platform_admin; приложение вызывает
-- её с организацией события (InSystemTenantTx), функция сверяет её с
-- контекстом транзакции и с текущей организацией устройства. Политика
-- владельца ограничена ровно блокировкой: привязанная строка становится
-- непривязанной со статусом BLOCKED (ограничение devices_binding_check:
-- BOUND ⇔ организация задана). Код привязки не перевыпускается: устройство
-- заблокировано, привязать его нельзя.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE POLICY definer_block ON devices.devices
    FOR UPDATE TO alveola_owner
    USING (tenant_id IS NOT NULL)
    WITH CHECK (tenant_id IS NULL AND status = 'BLOCKED');

-- +goose StatementBegin
-- devices.block(устройство, ожидаемая организация, момент) — блокировка.
-- Возвращает строку устройства ДО блокировки (по ней вызывающий публикует
-- событие с прежними организацией и площадкой); пустой результат —
-- устройства нет, оно не привязано (уже заблокировано) или привязано к
-- другой организации.
CREATE FUNCTION devices.block(p_device_id uuid, p_expected_tenant uuid, p_at timestamptz)
RETURNS SETOF devices.devices
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    v_ctx text := current_setting('app.tenant_id', true);
    v_old devices.devices;
BEGIN
    IF v_ctx IS NOT NULL AND v_ctx <> '' AND v_ctx::uuid IS DISTINCT FROM p_expected_tenant THEN
        RAISE EXCEPTION 'devices.block: организация контекста не совпадает с ожидаемой'
            USING ERRCODE = '42501';
    END IF;

    SELECT * INTO v_old FROM devices.devices
    WHERE device_id = p_device_id AND tenant_id = p_expected_tenant AND status = 'BOUND'
    FOR UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;

    -- Как при отвязке: площадка и помещение очищаются, номер привязки
    -- растёт — кэш разрешения отвергает устаревшую запись.
    UPDATE devices.devices
    SET tenant_id = NULL, site_id = NULL, room = NULL, status = 'BLOCKED',
        tenant_status = NULL, retention_days = NULL, unbound_at = p_at,
        binding_generation = binding_generation + 1
    WHERE device_id = p_device_id;

    RETURN NEXT v_old;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION devices.block(uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION devices.block(uuid, uuid, timestamptz) TO alveola_platform_admin;

-- +goose Down
DROP FUNCTION devices.block(uuid, uuid, timestamptz);
DROP POLICY definer_block ON devices.devices;
