# deploy/emqx

Конфигурация брокера EMQX 5.8.6 (решение ОВ-8) тестового контура R0
(задача R0.3.3). Одни и те же файлы использует локальное окружение
(`deploy/compose`), интеграционные тесты (`internal/platform/testkit`,
`testkit.EMQX`) и `staging` (`deploy/staging/install.sh`: ConfigMap из этих файлов, R0.3.9).

| Файл | Куда монтируется | Назначение |
|---|---|---|
| `emqx.conf` | `/opt/emqx/etc/emqx.conf` | Слушатели, аутентификация, ограничение частоты, источник ACL |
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
кодом `0x87` (Not authorized) в PUBACK.
