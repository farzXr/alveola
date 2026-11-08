-- Пользователи входа и база данных Alveola (00-conventions.md, раздел 10.1).
--
-- Выполняется суперпользователем через psql — в dev из
-- deploy/postgres/initdb.sh при первом старте контейнера, в тестах из
-- internal/platform/testkit. В кластере те же пользователи и права
-- создаёт CloudNativePG по deploy/staging/postgres.yaml (R0.3.9):
-- изменение здесь повторяется там.
--
--   psql -v ON_ERROR_STOP=1 -v owner_password=... -v app_password=... \
--        -v notifications_password=... -v ingestion_password=... \
--        -v monitoring_password=... -v runtime_password=... -v devices_password=... -d postgres -f bootstrap.sql
--
-- Здесь только пользователи входа и база. Групповые роли (alveola_app,
-- служебные роли реестра tenant-isolation.md, раздел 5) создаются
-- миграциями (R0.2.4): их состав меняется вместе со схемой и обязан
-- проверяться тем же набором изоляционных тестов.
--
-- Скрипт идемпотентен: повторный запуск приводит атрибуты и пароли к
-- указанным и не падает на существующих объектах. Переменные psql
-- (:'owner_password') внутри DO-блока не подставляются, поэтому условное
-- создание выражено через SELECT ... \gexec.

\set ON_ERROR_STOP on

-- alveola_owner — владелец базы и схем, от его имени выполняются
-- миграции. CREATEROLE нужен миграции R0.2.4: она создаёт групповые
-- роли и выдаёт их пользователю alveola. В PostgreSQL 16+ этот атрибут
-- позволяет управлять только ролями, созданными самим владельцем
-- (он получает на них ADMIN OPTION), и не даёт прав суперпользователя.
SELECT 'CREATE ROLE alveola_owner'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_owner')
\gexec
SELECT format(
    'ALTER ROLE alveola_owner WITH LOGIN NOSUPERUSER NOCREATEDB CREATEROLE '
    'NOREPLICATION NOBYPASSRLS INHERIT PASSWORD %L',
    :'owner_password')
\gexec

-- alveola — процесс приложения. Никаких атрибутов сверх LOGIN: права на
-- таблицы он получает только через членство в alveola_app, а служебные
-- роли — без наследования (GRANT ... WITH INHERIT FALSE, SET TRUE),
-- что выдаст миграция. NOBYPASSRLS указан явно: ни одна роль не обходит
-- защиту на уровне строк (tenant-isolation.md, раздел 3). NOINHERIT
-- (R1.8.6, как в staging, deploy/staging/postgres.yaml) — умолчание для
-- членства, выданного без WITH INHERIT: без наследования; миграции
-- задают его явно.
SELECT 'CREATE ROLE alveola'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola')
\gexec
SELECT format(
    'ALTER ROLE alveola WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
    'NOREPLICATION NOBYPASSRLS NOINHERIT PASSWORD %L',
    :'app_password')
\gexec

-- alveola_notifications — процесс сервиса Notifications (R2.5.1, G1-43):
-- свой пользователь со своим пулом. Права выдаёт миграция
-- 2079901_notifications_service_user.sql: только схема notifications и
-- ключи организаций.
SELECT 'CREATE ROLE alveola_notifications'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_notifications')
\gexec
SELECT format(
    'ALTER ROLE alveola_notifications WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
    'NOREPLICATION NOBYPASSRLS NOINHERIT PASSWORD %L',
    :'notifications_password')
\gexec

-- alveola_ingestion — процесс сервиса Telemetry Ingestion (R2.5.3): права
-- выдаёт миграция 2079903_ingestion_service_user.sql — только исходящая
-- таблица конвейера.
SELECT 'CREATE ROLE alveola_ingestion'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_ingestion')
\gexec
SELECT format(
    'ALTER ROLE alveola_ingestion WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
    'NOREPLICATION NOBYPASSRLS NOINHERIT PASSWORD %L',
    :'ingestion_password')
\gexec

-- alveola_monitoring и alveola_runtime — процессы сервисов Monitoring &
-- Rules и Device Runtime (R2.5.4): права выдают миграции
-- 2079905_rules_service_user.sql и 2079906_runtime_service_user.sql —
-- только схемы rules и runtime.
SELECT 'CREATE ROLE alveola_monitoring'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_monitoring')
\gexec
SELECT format(
    'ALTER ROLE alveola_monitoring WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
    'NOREPLICATION NOBYPASSRLS NOINHERIT PASSWORD %L',
    :'monitoring_password')
\gexec
SELECT 'CREATE ROLE alveola_runtime'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_runtime')
\gexec
SELECT format(
    'ALTER ROLE alveola_runtime WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
    'NOREPLICATION NOBYPASSRLS NOINHERIT PASSWORD %L',
    :'runtime_password')
\gexec

-- alveola_devices — процесс сервиса devices (Device Identity и Device
-- Provisioning, R2.5.5): права выдаёт миграция
-- 2079908_devices_service_user.sql — только схема devices и роли модулей
-- устройств.
SELECT 'CREATE ROLE alveola_devices'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_devices')
\gexec
SELECT format(
    'ALTER ROLE alveola_devices WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
    'NOREPLICATION NOBYPASSRLS NOINHERIT PASSWORD %L',
    :'devices_password')
\gexec

-- Пользователи сервисов R2.5.6: права выдают миграции 2079909–2079913.
-- alveola_tenant — процесс сервиса tenant (Tenant Management) — только схема tenants (2079909_tenant_service_user.sql).
SELECT 'CREATE ROLE alveola_tenant'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_tenant')
\gexec
SELECT format(
    'ALTER ROLE alveola_tenant WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
    'NOREPLICATION NOBYPASSRLS NOINHERIT PASSWORD %L',
    :'tenant_password')
\gexec
-- alveola_identity — процесс сервиса identity (Identity & Access) — только схема profiles (2079910_identity_service_user.sql).
SELECT 'CREATE ROLE alveola_identity'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_identity')
\gexec
SELECT format(
    'ALTER ROLE alveola_identity WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
    'NOREPLICATION NOBYPASSRLS NOINHERIT PASSWORD %L',
    :'identity_password')
\gexec
-- alveola_admin — процесс сервиса admin (Platform Admin) — только схема audit (2079911_admin_service_user.sql).
SELECT 'CREATE ROLE alveola_admin'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_admin')
\gexec
SELECT format(
    'ALTER ROLE alveola_admin WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
    'NOREPLICATION NOBYPASSRLS NOINHERIT PASSWORD %L',
    :'admin_password')
\gexec
-- alveola_scheduler — процесс планировщика — только схема scheduler и роли заданий (2079912_scheduler_service_user.sql).
SELECT 'CREATE ROLE alveola_scheduler'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_scheduler')
\gexec
SELECT format(
    'ALTER ROLE alveola_scheduler WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
    'NOREPLICATION NOBYPASSRLS NOINHERIT PASSWORD %L',
    :'scheduler_password')
\gexec
-- alveola_gateway — процесс Gateway (BFF) — без схемы, только журнал доставок подписок (2079913_gateway_service_user.sql).
SELECT 'CREATE ROLE alveola_gateway'
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'alveola_gateway')
\gexec
SELECT format(
    'ALTER ROLE alveola_gateway WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE '
    'NOREPLICATION NOBYPASSRLS NOINHERIT PASSWORD %L',
    :'gateway_password')
\gexec

-- Одна база на все контексты, схема на контекст (06-data-contracts.md,
-- раздел 4.2). CREATE DATABASE нельзя выполнить внутри транзакции и
-- через DO, поэтому тоже \gexec.
SELECT 'CREATE DATABASE alveola OWNER alveola_owner ENCODING ''UTF8'' TEMPLATE template0'
WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'alveola')
\gexec

-- Подключаться к базе могут только её владелец и приложение. По
-- умолчанию CONNECT выдан PUBLIC, то есть любой роли кластера.
REVOKE ALL ON DATABASE alveola FROM PUBLIC;
GRANT CONNECT, TEMPORARY ON DATABASE alveola TO alveola;
