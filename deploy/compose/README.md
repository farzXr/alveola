# Локальное окружение dev

Docker Compose с минимальным набором зависимостей платформы: по одному
экземпляру, без кластеризации, данные синтетические и эфемерные
(`10-test-strategy.md`, раздел 3; `11-cicd-and-environments.md`,
раздел 4). Приложение в окружение не входит: оно запускается на хосте
(`make run`, R0.2.3) и обращается к сервисам по `localhost`.

## Запуск и остановка

```sh
cp .env.example .env   # один раз; при необходимости поправить значения
make up                # PKI dev (make dev-pki), поднять и дождаться, пока все сервисы станут healthy
make ps                # состояние сервисов
make down              # остановить и удалить данные (тома)
```

`make up` вызывает `docker compose up -d --wait`: команда возвращает
управление только после того, как каждый сервис прошёл свою проверку
готовности, и завершается ошибкой, если хотя бы один не стал healthy за
300 секунд. Без `.env` действуют значения по умолчанию из
`docker-compose.yml` — те же, что в `.env.example`.

`make down` удаляет и тома: окружение `dev` эфемерно, и следующий
`make up` начинается с чистой базы. Пользователи PostgreSQL создаются
заново при первом старте контейнера (`deploy/postgres/initdb.sh`).

## Сервисы

| Сервис | Образ | Адрес на хосте | Учётные данные (`.env`) |
|---|---|---|---|
| PostgreSQL 17 | `postgres:17-alpine` | `localhost:5432`, база `alveola` | `postgres` / `DEV_PG_SUPERUSER_PASSWORD`; `alveola_owner` / `DEV_PG_OWNER_PASSWORD`; `alveola` / `DEV_PG_APP_PASSWORD`; `alveola_notifications` / `DEV_PG_NOTIFICATIONS_PASSWORD`; `alveola_ingestion` / `DEV_PG_INGESTION_PASSWORD`; `alveola_monitoring` / `DEV_PG_MONITORING_PASSWORD`; `alveola_runtime` / `DEV_PG_RUNTIME_PASSWORD`; `alveola_devices` / `DEV_PG_DEVICES_PASSWORD` |
| ClickHouse 25.3 | `clickhouse/clickhouse-server:25.3` | HTTP `localhost:8123`, native `localhost:9000`, база `telemetry` (таблицы — `make migrate`) | `DEV_CH_USER` / `DEV_CH_PASSWORD` |
| Redis 8 | `redis:8-alpine` | `localhost:6379` | без пароля |
| EMQX 5.8.9 | `emqx/emqx:5.8.9` | MQTT устройств `mqtts://localhost:8883` (только mTLS, R1.1.4), MQTT сервисов `localhost:1884`, панель <http://localhost:18083> | панель: `admin` / `DEV_EMQX_DASHBOARD_PASSWORD`; устройства — операционный сертификат (`go run ./test/devicesim`, `deploy/emqx/README.md`); сервисы — `deploy/emqx/auth-bootstrap.csv` |
| step-ca 0.30.2 | `smallstep/step-ca:0.30.2` | API <https://localhost:9443> (R1.1.1) | провизионер `alveola-provisioning`, ключ — `deploy/compose/pki/provisioner.key.json` |
| Permify 1.7.4 | `ghcr.io/permify/permify:v1.7.4` | HTTP API <http://localhost:3476> (R1.3.1), хранилище — база `permify` того же PostgreSQL | ключ `DEV_PERMIFY_TOKEN`; владелец базы `permify` / `DEV_PERMIFY_DB_PASSWORD` |
| Keycloak 26.3 | `quay.io/keycloak/keycloak:26.3` | <http://localhost:8180> | `DEV_KC_ADMIN_USER` / `DEV_KC_ADMIN_PASSWORD` |
| Mailpit | `axllent/mailpit:latest` | SMTP `localhost:1025`, веб-интерфейс <http://localhost:8025> | — |

Порты опубликованы только на `127.0.0.1`. Если порт на хосте занят
другим процессом, задайте другой в `.env` (`DEV_PG_PORT=55432` и т. п.):
меняется только порт на хосте, внутри сети Compose сервисы доступны на
стандартных портах.

## Что где настраивается

| Файл | Назначение | Задача |
|---|---|---|
| `deploy/postgres/bootstrap.sql` | Пользователи входа `alveola_owner`, `alveola` и база `alveola`; общий с testcontainers и Helm | R0.1.4 |
| `deploy/postgres/initdb.sh` | Вызов `bootstrap.sql` с паролями из окружения при первом старте | R0.1.4 |
| `deploy/postgres/permify.sh` | Владелец `permify` и база `permify` движка авторизации при первом старте | R1.3.1 |
| `deploy/keycloak/*.json` | Области Keycloak, импортируемые при старте | R0.4.1 |
| `deploy/emqx/` | Слушатели, ACL, ограничение частоты; mTLS устройств — сертификаты из `deploy/compose/pki` | R0.3.3, R1.1.4 |
| `.env.example`, `ALVEOLA_PROVISIONING__*` | Точка входа устройств приложения на `https://localhost:8443` (mTLS): сертификат сервера и наборы доверия — из `deploy/compose/pki` | R1.1.2 |
| `deploy/step-ca/`, `deploy/compose/pki/` | Конфигурация step-ca; PKI dev (`make dev-pki` → `deploy/pki/pki.sh dev`, вне git, `make down` её не удаляет) | R1.1.1 |

Групповые роли PostgreSQL (`alveola_app` и служебные) и схемы создаются
миграциями (`make migrate`, R0.2.4), а не при старте контейнера; таблицы
ClickHouse — тоже (`alveola migrate clickhouse up`, R0.3.4); схему
отношений в Permify записывает `alveola migrate permify` (R1.3.1), свои
таблицы в базе `permify` Permify создаёт сам при старте.
