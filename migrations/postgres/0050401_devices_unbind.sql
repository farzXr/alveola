-- +goose Up
-- R0.5.4 — отвязка устройства функцией devices.unbind (tenant-isolation.md,
-- строка И-2; FR-14b, FR-17; C4 L4 10f/08-binding-manager.puml, unbindFlow)
-- и перевыпуск кода привязки (ResetClaimCode, FR-14a, FR-14b).
--
-- Смена tenant_id → NULL не проходит WITH CHECK общей политики ни под
-- каким контекстом: старое значение не равно новому. Строка И-2 реестра
-- выносит отвязку в функцию SECURITY DEFINER: операция атомарна (смена
-- привязки и перевыпуск кода — одна транзакция, 10f/08), а право
-- выполнения — только у роли alveola_platform_admin. Администратор
-- организации отвязывает своё устройство той же функцией: приложение
-- вызывает её под этой ролью (InSystemTenantTx) с организацией из
-- проверенного контекста запроса, и функция сверяет её с контекстом
-- транзакции и с текущей организацией устройства.
--
-- Функция выполняется от владельца схемы (alveola_owner), а таблица под
-- FORCE ROW LEVEL SECURITY: владелец подчиняется политикам, и без
-- собственных политик функция не видела бы ни одной строки. Политики
-- владельца ограничены ровно отвязкой: изменить можно только
-- привязанную строку и только сделав её непривязанной. Пользователь
-- приложения alveola в роль владельца не входит, и политики владельца на
-- его запросы не действуют.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE POLICY definer_read ON devices.devices
    FOR SELECT TO alveola_owner
    USING (true);
CREATE POLICY definer_unbind ON devices.devices
    FOR UPDATE TO alveola_owner
    USING (tenant_id IS NOT NULL)
    WITH CHECK (tenant_id IS NULL AND status = 'UNBOUND');

-- +goose StatementBegin
-- devices.unbind(устройство, ожидаемая организация, имитовставка нового
-- кода привязки, момент) — отвязка и перевыпуск кода одной операцией.
-- Возвращает строку устройства ДО отвязки (по ней вызывающий публикует
-- событие с прежними организацией и площадкой); пустой результат —
-- устройства нет, оно не привязано или привязано к другой организации
-- (вызывающий отвечает «не найдено», FR-51). Расширение реестровой
-- сигнатуры (device_id, expected_tenant): код генерирует приложение — в
-- базе только его имитовставка с ключом, которого у базы нет, — а
-- момент берётся из часов приложения (clock.Clock).
CREATE FUNCTION devices.unbind(p_device_id uuid, p_expected_tenant uuid, p_claim_code_hmac bytea, p_at timestamptz)
RETURNS SETOF devices.devices
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
DECLARE
    v_ctx text := current_setting('app.tenant_id', true);
    v_old devices.devices;
BEGIN
    -- Контекст организации транзакции, если он задан, обязан совпадать с
    -- ожидаемой организацией: вызов от имени администратора организации
    -- не отвяжет устройство другой.
    IF v_ctx IS NOT NULL AND v_ctx <> '' AND v_ctx::uuid IS DISTINCT FROM p_expected_tenant THEN
        RAISE EXCEPTION 'devices.unbind: организация контекста не совпадает с ожидаемой'
            USING ERRCODE = '42501';
    END IF;
    IF p_claim_code_hmac IS NULL OR octet_length(p_claim_code_hmac) <> 32 THEN
        RAISE EXCEPTION 'devices.unbind: нужна имитовставка нового кода привязки'
            USING ERRCODE = '22023';
    END IF;

    SELECT * INTO v_old FROM devices.devices
    WHERE device_id = p_device_id AND tenant_id = p_expected_tenant AND status = 'BOUND'
    FOR UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;

    -- Площадка и помещение очищаются: устройство, вернувшееся к другой
    -- организации, не должно нести ссылку на площадку и подпись прежнего
    -- владельца (10f/08). Номер привязки растёт: по нему кэш разрешения
    -- отвергает устаревшую запись (06-data-contracts.md, раздел 3.6).
    UPDATE devices.devices
    SET tenant_id = NULL, site_id = NULL, room = NULL, status = 'UNBOUND',
        tenant_status = NULL, retention_days = NULL, unbound_at = p_at,
        binding_generation = binding_generation + 1
    WHERE device_id = p_device_id;

    -- Новый код (FR-14b): прежний недействителен, счёт попыток обнулён.
    -- Устройству, занесённому служебной регистрацией (R0.3.2), кода ещё не
    -- было — строка создаётся.
    INSERT INTO devices.device_claims (device_id, claim_code_hmac, rotated_at)
    VALUES (p_device_id, p_claim_code_hmac, p_at)
    ON CONFLICT (device_id) DO UPDATE
        SET claim_code_hmac = EXCLUDED.claim_code_hmac, failed_attempts = 0,
            locked_until = NULL, rotated_at = EXCLUDED.rotated_at;

    RETURN NEXT v_old;
END
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION devices.unbind(uuid, uuid, bytea, timestamptz) FROM PUBLIC;
GRANT USAGE ON SCHEMA devices TO alveola_platform_admin;
GRANT EXECUTE ON FUNCTION devices.unbind(uuid, uuid, bytea, timestamptz) TO alveola_platform_admin;

-- Перевыпуск кода непривязанного устройства (ResetClaimCode) — роль
-- привязки (И-1): ей нужен момент выпуска кода.
GRANT UPDATE (rotated_at) ON devices.device_claims TO alveola_binder;

-- +goose Down
REVOKE UPDATE (rotated_at) ON devices.device_claims FROM alveola_binder;
DROP FUNCTION devices.unbind(uuid, uuid, bytea, timestamptz);
REVOKE USAGE ON SCHEMA devices FROM alveola_platform_admin;
DROP POLICY definer_unbind ON devices.devices;
DROP POLICY definer_read ON devices.devices;
