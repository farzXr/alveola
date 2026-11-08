#!/usr/bin/env bash
#
# Порождает модели Bob из схемы базы после применения миграций
# (00-conventions.md, раздел 10.3; 13a-technology-stack.md, раздел 3.5).
#
# Схема принадлежит миграциям goose, а Bob порождает код из результата их
# применения: DDL не дублируется в двух местах. Поэтому скрипт:
#   1. поднимает временный PostgreSQL той же версии, что dev и тесты
#      (postgres:17-alpine), на свободном порту 127.0.0.1;
#   2. создаёт пользователей тем же deploy/postgres/bootstrap.sql;
#   3. применяет миграции подкомандой alveola migrate up — тем же кодом,
#      что в кластере;
#   4. создаёт служебные таблицы тестов internal/platform/testkit/sql/*.sql
#      (их модели нужны фикстурам);
#   5. запускает bobgen-psql (go tool, версия закреплена в go.mod) для
#      каждого файла bobgen.yaml в internal/ — из его каталога, поэтому
#      модели ложатся рядом с ним;
#   6. удаляет контейнер в любом случае.
#
# Использование: scripts/gen-db.sh (make gen-db). Нужен Docker.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
IMAGE="postgres:17-alpine"
NAME="alveola-gen-db-$$"
OWNER_PASSWORD="alveola_owner"
APP_PASSWORD="alveola"

cd "$ROOT"

cleanup() { docker rm -f "$NAME" >/dev/null 2>&1 || true; }
trap cleanup EXIT

docker run -d --rm --name "$NAME" \
    -e POSTGRES_PASSWORD=postgres \
    -p 127.0.0.1::5432 \
    -v "$ROOT/deploy/postgres/bootstrap.sql:/alveola/bootstrap.sql:ro" \
    "$IMAGE" >/dev/null

# При первом старте образ запускает сервер дважды: временно, только на
# сокете (для initdb-скриптов), и окончательно — на TCP. Проверка по TCP
# отличает второй запуск от первого.
for _ in $(seq 1 60); do
    if docker exec "$NAME" pg_isready -q -h 127.0.0.1 -U postgres; then
        break
    fi
    sleep 1
done
docker exec "$NAME" pg_isready -q -h 127.0.0.1 -U postgres

docker exec "$NAME" psql -q -v ON_ERROR_STOP=1 -U postgres -d postgres \
    -v owner_password="$OWNER_PASSWORD" -v app_password="$APP_PASSWORD" -v notifications_password="$APP_PASSWORD" -v ingestion_password="$APP_PASSWORD" \
    -v monitoring_password="$APP_PASSWORD" -v runtime_password="$APP_PASSWORD" -v devices_password="$APP_PASSWORD" \
    -v tenant_password="$APP_PASSWORD" -v identity_password="$APP_PASSWORD" -v admin_password="$APP_PASSWORD" \
    -v scheduler_password="$APP_PASSWORD" -v gateway_password="$APP_PASSWORD" \
    -f /alveola/bootstrap.sql

PORT="$(docker port "$NAME" 5432/tcp | head -n1 | sed 's/.*://')"
OWNER_DSN="postgres://alveola_owner:${OWNER_PASSWORD}@127.0.0.1:${PORT}/alveola?sslmode=disable"
APP_DSN="postgres://alveola:${APP_PASSWORD}@127.0.0.1:${PORT}/alveola?sslmode=disable"

# Окружение очищается от ALVEOLA_* вызывающей оболочки: конфигурация
# отвергает неизвестные ключи, а значения из .env здесь не нужны.
env $(env | sed -n 's/^\(ALVEOLA_[^=]*\)=.*/-u \1/p') \
    ALVEOLA_PG__DSN="$APP_DSN" ALVEOLA_PG__MIGRATE_DSN="$OWNER_DSN" \
    go run ./cmd/alveola migrate up

for f in internal/platform/testkit/sql/*.sql; do
    docker exec -i "$NAME" psql -q -v ON_ERROR_STOP=1 -U alveola_owner -d alveola <"$f"
done

configs="$(find internal -name bobgen.yaml | sort)"
if [[ -z "$configs" ]]; then
    echo "нет файлов bobgen.yaml в internal/: порождать нечего"
    exit 0
fi
for cfg in $configs; do
    dir="$(dirname "$cfg")"
    echo "bobgen-psql: $cfg"
    (cd "$dir" && PSQL_DSN="$OWNER_DSN" go tool bobgen-psql -c bobgen.yaml)
done
