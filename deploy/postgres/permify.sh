#!/bin/sh
# База движка авторизации Permify в локальном окружении dev (R1.3.1).
#
# Отдельная база со своим владельцем: Permify создаёт в ней собственные
# таблицы (database.auto_migrate) и не получает прав на базу alveola —
# так же, как Keycloak и step-ca в кластере (deploy/staging/postgres.yaml).
# Выполняется образом postgres один раз — при пустом каталоге данных,
# после 10-alveola.sh.
set -eu

psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname postgres \
    -v permify_password="$PERMIFY_DB_PASSWORD" <<'SQL'
CREATE ROLE permify LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'permify_password';
CREATE DATABASE permify OWNER permify ENCODING 'UTF8';
REVOKE ALL ON DATABASE permify FROM PUBLIC;
SQL
