-- +goose Up
-- R2.5.6 — пользователь базы Gateway (BFF). Схемы домена у Gateway нет: данные
-- модулей он получает по gRPC, сессии и кэши — в Redis. В базе — только
-- журнал доставок своих подписок (platform.bus_deliveries, префикс
-- gateway.) и запись отказа рядом с *.dlq.v1 (И-7).
--
-- alveola_svc_gateway — группа прав (адресат политики журнала доставок).
-- Монолиту она не нужна: у него журнал доставок — от рабочей роли.
--
-- alveola_gateway — пользователь входа. Пароль и LOGIN задают
-- bootstrap.sql (dev, тесты) и managed.roles CloudNativePG (кластер).
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_svc_gateway') THEN
        CREATE ROLE alveola_svc_gateway NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_gateway') THEN
        CREATE ROLE alveola_gateway NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOINHERIT;
    END IF;
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO alveola_gateway', current_database());
END
$$;
-- +goose StatementEnd

GRANT alveola_svc_gateway TO alveola_gateway WITH INHERIT TRUE, SET FALSE;
GRANT alveola_dlq_writer TO alveola_gateway WITH INHERIT FALSE, SET TRUE;

GRANT USAGE ON SCHEMA platform TO alveola_svc_gateway;

GRANT SELECT, INSERT, UPDATE, DELETE ON platform.bus_deliveries TO alveola_svc_gateway;
CREATE POLICY bus_deliveries_gateway ON platform.bus_deliveries TO alveola_svc_gateway
    USING (consumer LIKE 'gateway.%') WITH CHECK (consumer LIKE 'gateway.%');

-- +goose Down
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

DROP POLICY bus_deliveries_gateway ON platform.bus_deliveries;
REVOKE ALL ON platform.bus_deliveries FROM alveola_svc_gateway;
REVOKE USAGE ON SCHEMA platform FROM alveola_svc_gateway;

-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM alveola_gateway', current_database());
END
$$;
-- +goose StatementEnd
-- Роли не удаляются: они общие для кластера (шаблон тестов, вторая база
-- dev).
REVOKE alveola_dlq_writer FROM alveola_gateway;
REVOKE alveola_svc_gateway FROM alveola_gateway;
