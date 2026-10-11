-- +goose Up
-- R1.4.5 — принудительная перепривязка устройства A → B функцией
-- devices.rebind (tenant-isolation.md, строка И-2; FR-34, FR-14b, FR-17a;
-- C4 L4 10f/12-force-rebind-handler.puml).
--
-- Смена tenant_id с одной организации на другую не проходит WITH CHECK
-- ни одной политики (старое значение не равно новому), поэтому — функция
-- SECURITY DEFINER, право выполнения — только у alveola_platform_admin.
-- Расширение реестровой сигнатуры (device_id, from_tenant, to_tenant):
-- копию статуса и срок хранения ЦЕЛЕВОЙ организации, имитовставку нового
-- кода привязки и момент передаёт приложение (ключа и часов у базы нет).
--
-- Функция одной операцией: сверяет ожидаемую ПРЕЖНЮЮ организацию с
-- текущей (FR-34: ошибка в идентификаторе устройства не перепривязывает
-- произвольное устройство) и контекст транзакции — с ЦЕЛЕВОЙ (вызов
-- выполняется в контексте целевой организации: в той же транзакции
-- проверяется её предел устройств), очищает площадку и помещение
-- прежнего владельца, ставит организацию, копию её статуса, срок
-- хранения, момент привязки, увеличивает номер привязки и перевыпускает
-- код (прежний, известный прежнему владельцу, недействителен, FR-14b).
-- Возвращает строку ДО перепривязки; пустой результат — устройства нет,
-- оно не привязано или привязано не к ожидаемой организации.
--
-- Владельцу схемы под FORCE ROW LEVEL SECURITY нужна политика изменения
-- привязанной строки в привязанную: definer_rebind (definer_unbind
-- разрешает только отвязку). Пользователь приложения в роль владельца не
-- входит, и политики владельца на его запросы не действуют.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE POLICY definer_rebind ON devices.devices
    FOR UPDATE TO alveola_owner
    USING (tenant_id IS NOT NULL)
    WITH CHECK (tenant_id IS NOT NULL AND status = 'BOUND');

-- +goose StatementBegin
CREATE FUNCTION devices.rebind(p_device_id uuid, p_from_tenant uuid, p_to_tenant uuid, p_tenant_status text,
                               p_retention_days integer, p_claim_code_hmac bytea, p_at timestamptz)
RETURNS SETOF devices.devices
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    v_ctx text := current_setting('app.tenant_id', true);
    v_old devices.devices;
BEGIN
    IF v_ctx IS NOT NULL AND v_ctx <> '' AND v_ctx::uuid IS DISTINCT FROM p_to_tenant THEN
        RAISE EXCEPTION 'devices.rebind: организация контекста не совпадает с целевой'
            USING ERRCODE = '42501';
    END IF;
    IF p_from_tenant IS NULL OR p_to_tenant IS NULL OR p_from_tenant = p_to_tenant THEN
        RAISE EXCEPTION 'devices.rebind: прежняя и целевая организации обязательны и различны'
            USING ERRCODE = '22023';
    END IF;
    IF p_claim_code_hmac IS NULL OR octet_length(p_claim_code_hmac) <> 32 THEN
        RAISE EXCEPTION 'devices.rebind: нужна имитовставка нового кода привязки'
            USING ERRCODE = '22023';
    END IF;

    SELECT * INTO v_old FROM devices.devices
    WHERE device_id = p_device_id AND tenant_id = p_from_tenant AND status = 'BOUND'
    FOR UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;

    UPDATE devices.devices
    SET tenant_id = p_to_tenant, site_id = NULL, room = NULL, tenant_status = p_tenant_status,
        retention_days = p_retention_days, bound_at = p_at, binding_generation = binding_generation + 1
    WHERE device_id = p_device_id;

    INSERT INTO devices.device_claims (device_id, claim_code_hmac, rotated_at)
    VALUES (p_device_id, p_claim_code_hmac, p_at)
    ON CONFLICT (device_id) DO UPDATE
        SET claim_code_hmac = EXCLUDED.claim_code_hmac, failed_attempts = 0,
            locked_until = NULL, rotated_at = EXCLUDED.rotated_at;

    RETURN NEXT v_old;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION devices.rebind(uuid, uuid, uuid, text, integer, bytea, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION devices.rebind(uuid, uuid, uuid, text, integer, bytea, timestamptz) TO alveola_platform_admin;

-- +goose Down
DROP FUNCTION devices.rebind(uuid, uuid, uuid, text, integer, bytea, timestamptz);
DROP POLICY definer_rebind ON devices.devices;
