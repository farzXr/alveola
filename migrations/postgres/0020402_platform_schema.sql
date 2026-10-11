-- +goose Up
-- R0.2.4 — схема platform и умолчания прав базы.
--
-- Схема platform принадлежит платформенному слою (06-data-contracts.md,
-- раздел 4.2): в ней появятся platform.failed_messages (R0.2.10) и
-- служебные таблицы пакетов platform. Схемы модулей создают задачи
-- модулей вместе с первой таблицей.
-- Пределы ожидания блокировки и выполнения: миграция, вставшая в
-- очередь за долгим запросом, не должна блокировать за собой весь
-- трафик (squawk: require-lock-timeout, require-statement-timeout).
-- LOCAL — до конца транзакции миграции.
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE SCHEMA platform;
REVOKE ALL ON SCHEMA platform FROM PUBLIC;
GRANT USAGE ON SCHEMA platform TO alveola_app;

-- По умолчанию право EXECUTE на новую функцию получает PUBLIC, то есть и
-- рабочая роль приложения. Для функций SECURITY DEFINER это обход
-- изоляции: devices.unbind и devices.rebind (И-2) обязаны быть доступны
-- только alveola_platform_admin (TC-FR34-02). Умолчание снимается для
-- всех будущих функций владельца схем; право выдаётся явно.
ALTER DEFAULT PRIVILEGES FOR ROLE alveola_owner REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;

-- +goose Down
ALTER DEFAULT PRIVILEGES FOR ROLE alveola_owner GRANT EXECUTE ON FUNCTIONS TO PUBLIC;
DROP SCHEMA platform;
