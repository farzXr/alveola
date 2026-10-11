# deploy/emqx

Конфигурация брокера EMQX 5.8.6 (решение ОВ-8) тестового контура R0
(задача R0.3.3). Одни и те же файлы использует локальное окружение
(`deploy/compose`), интеграционные тесты (`internal/platform/testkit`,
`testkit.EMQX`) и `staging` (`deploy/staging/install.sh`: ConfigMap из этих файлов, R0.3.9).

| Файл | Куда монтируется | Назначение |
|---|---|---|
| `emqx.conf` | `/opt/emqx/etc/emqx.conf` | Слушатели, аутентификация, ограничение частоты, источники авторизации: hook приложения (R0.6.1) и файловый ACL |
| `acl.conf` | `/opt/emqx/etc/acl.conf` | Устройство — только свои топики; сервис приёма — только общие подписки на телеметрию (R0.3.4) и признаки живости (R0.5.5) |
| `auth-bootstrap.csv` | `/opt/emqx/etc/auth-bootstrap.csv` | Учётные записи сервисов слушателя 1884 (dev); в кластере — из секрета |

## Слушатели

| Порт | Кто подключается | Аутентификация | Ограничение частоты |
|---|---|---|---|
| 1883 | Устройства | JWT HS256 в поле пароля; `sub` = идентификатор клиента = `device_id` | 1 сообщение/с, 2 КБ/с на клиента; 50 подключений/с на слушатель |
| 1884 | Сервисы платформы (подписчик конвейера приёма) | Встроенная база (`auth-bootstrap.csv`) | Нет |

Секрет токенов устройств задаётся только переменной окружения
`EMQX_LISTENERS__TCP__DEFAULT__AUTHENTICATION__1__SECRET` (не короче 32
байт) и совпадает с `mqtt.device_token_secret` приложения. Без неё брокер
не стартует.

## Авторизационный hook приложения (R0.6.1)

Первый источник авторизации — HTTP-запрос к служебному слушателю
приложения `POST /broker/authz` (`internal/telemetry/ingestion/adapter/brokerauthz`)
на каждую публикацию. Приложение отвечает `deny` на публикацию показаний
непривязанного или заблокированного устройства и устройства
приостановленной или заблокированной организации — брокер возвращает
устройству `0x87` (Not authorized), сообщение не доходит до конвейера
приёма и очереди неразобранных (`06-data-contracts.md`, раздел 3.8). На
всё остальное — `ignore`, и решает файловый ACL. Счётчик отказов —
`emqx_authorization_deny` брокера и `alveola_ingestion_broker_authz_total`
приложения.

| Окружение | Адрес hook | Где задан |
|---|---|---|
| dev (`deploy/compose`, приложение — `make run`) | `http://host.docker.internal:9090/broker/authz` | `emqx.conf` |
| тесты (`testkit.EMQX`) | сервер теста на машине, где он запущен | `EMQX_AUTHORIZATION__SOURCES__1__URL` |
| staging | `http://alveola:9090/broker/authz` | `EMQX_AUTHORIZATION__SOURCES__1__URL` (`deploy/staging/emqx.yaml`) |

Если приложение не отвечает (не запущено, тайм-аут 1 с), брокер считает
ответ `ignore` и пишет в свой журнал `http_server_query_failed`: приём
продолжается, а штатный отказ отбрасывает конвейер, повторяющий ту же
проверку.

## Подключение тестового устройства вручную

```sh
make up && make migrate
go run ./cmd/alveola tenant create --name "Тестовая организация"      # → tenant_id
go run ./cmd/alveola device register --tenant <tenant_id> --serial ALV-0001  # → device_id
go run ./cmd/alveola device token --id <device_id>                    # → client_id, password
mosquitto_pub -h localhost -p 1883 -V mqttv5 -q 1 \
  -i <device_id> -u <device_id> -P <password> \
  -t devices/<device_id>/telemetry -m '{"co2_ppm":640,"temperature_c":22.5,"humidity_pct":45}'
```

Публикация в чужой топик (`devices/<другой id>/telemetry`) отклоняется
кодом `0x87` (Not authorized) в PUBACK. Тем же кодом с R0.6.1 отклоняется
публикация отвязанного устройства и устройства приостановленной
организации (при запущенном приложении).
