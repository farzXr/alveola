#!/bin/sh
# Первичная инициализация PostgreSQL в локальном окружении dev.
#
# Образ postgres выполняет файлы из /docker-entrypoint-initdb.d один раз —
# при пустом каталоге данных. bootstrap.sql смонтирован вне этого
# каталога: иначе образ выполнил бы его сам, без переменных psql, и
# инициализация упала бы на :'owner_password'.
set -eu

psql -v ON_ERROR_STOP=1 \
    --username "$POSTGRES_USER" --dbname postgres \
    -v owner_password="$ALVEOLA_OWNER_PASSWORD" \
    -v app_password="$ALVEOLA_APP_PASSWORD" \
    -v notifications_password="$ALVEOLA_NOTIFICATIONS_PASSWORD" \
    -v ingestion_password="$ALVEOLA_INGESTION_PASSWORD" \
    -v monitoring_password="$ALVEOLA_MONITORING_PASSWORD" \
    -v runtime_password="$ALVEOLA_RUNTIME_PASSWORD" \
    -v devices_password="$ALVEOLA_DEVICES_PASSWORD" \
    -v tenant_password="$ALVEOLA_TENANT_PASSWORD" \
    -v identity_password="$ALVEOLA_IDENTITY_PASSWORD" \
    -v admin_password="$ALVEOLA_ADMIN_PASSWORD" \
    -v scheduler_password="$ALVEOLA_SCHEDULER_PASSWORD" \
    -v gateway_password="$ALVEOLA_GATEWAY_PASSWORD" \
    -f /alveola/bootstrap.sql
