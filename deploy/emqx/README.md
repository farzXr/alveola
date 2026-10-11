# deploy/emqx

Конфигурация брокера EMQX 5.8.6 (решение ОВ-8) (задачи R0.3.3 — слушатели, ACL,
ограничение частоты, R1.1.4 — устройства только по сертификату — и R1.1.5 —
список отзыва и HTTP API для отзыва). Одни и те же файлы использует локальное окружение
(`deploy/compose`), интеграционные тесты (`internal/platform/testkit`,
`testkit.EMQX`) и `staging` (`deploy/staging/install.sh`: ConfigMap из этих файлов, R0.3.9).

| Файл | Куда монтируется | Назначение |
|---|---|---|
| `emqx.conf` | `/opt/emqx/etc/emqx.conf` | Слушатели, аутентификация, ограничение частоты, источники авторизации: hook приложения (R0.6.1) и файловый ACL |
| `acl.conf` | `/opt/emqx/etc/acl.conf` | Устройство — только свои топики; сервис приёма — только общие подписки на телеметрию (R0.3.4) и признаки живости (R0.5.5) |
| `auth-bootstrap.csv` | `/opt/emqx/etc/auth-bootstrap.csv` | Учётные записи сервисов слушателя 1884 (dev); в кластере — из секрета |
| `api-keys.bootstrap` | `/opt/emqx/etc/api-keys.bootstrap` | Ключ HTTP API приложения (dev): запрет идентификатора клиента и разрыв сессии при отзыве сертификата (R1.1.5); в кластере — Secret `emqx`, ключ `api-keys` |
| — (PKI, R1.1.1) | `/opt/emqx/etc/certs/{device-ca.pem,server.crt,server.key}` | Доверие к сертификатам устройств (корень и центр step-ca) и сертификат сервера: dev — `deploy/compose/pki` (`make dev-pki`), тесты — `testkit.PKI`, staging — ConfigMap `device-pki` и Secret `emqx-tls` (пути — переменными `EMQX_LISTENERS__SSL__DEFAULT__SSL_OPTIONS__*`, `deploy/staging/emqx.yaml`) |

## Слушатели

| Порт | Кто подключается | Аутентификация | Ограничение частоты |
|---|---|---|---|
| 8883 (TLS) | Устройства | Сертификат клиента под корнем устройств (`device-ca.pem`); идентификатор клиента — CN сертификата = `device_id` (`mqtt.peer_cert_as_clientid = cn`), имя пользователя — MD5 сертификата (`mqtt.peer_cert_as_username = md5`, R1.1.6: по нему hook находит сертификат в реестре) | 1 сообщение/с, 2 КБ/с на клиента; 50 подключений/с на слушатель |
| 1884 | Сервисы платформы (подписчик конвейера приёма) | Встроенная база (`auth-bootstrap.csv`) | Нет |

Слушателя 1883 без TLS и аутентификации по токену JWT (R0.3.3) нет с
R1.1.4. Под корнем устройств — только центр step-ca: брокер (OTP ssl)
назначение ключа клиента не проверяет и принял бы любой сертификат с
цепочкой до корня из `device-ca.pem`, поэтому заводские и серверные
сертификаты выпущены под своими корнями (`deploy/pki/README.md`).
Заводской сертификат к брокеру не допускается — проверено тестом
`deploy/emqx/emqx_integration_test.go`.

Продлённый сертификат сервера брокер подхватывает без перезапуска: файлы
читаются заново при новых рукопожатиях после очистки кэша PEM OTP (не
дольше 2 минут; проверено на 5.8.6). В кластере файлы обновляет kubelet —
поэтому тома смонтированы каталогами, а не через `subPath`.

## Список отзыва (R1.1.5)

Слушатель устройств проверяет сертификат по списку отзыва при каждом
подключении (`ssl_options.enable_crl_check`). Список брокер забирает сам по
адресу из расширения `crlDistributionPoints` сертификата — это служебный
слушатель приложения `GET /pki/device.crl`
(`internal/device/provisioning/adapter/crl`), который получает список у
step-ca раз в 10 с и сразу после каждого отзыва.

| Окружение | Адрес списка (в сертификатах устройств) | Где задан |
|---|---|---|
| dev (`make run`) | `http://host.docker.internal:9090/pki/device.crl` | `deploy/pki/pki.sh dev` → `deploy/compose/pki/step-ca.json` |
| тесты | сервер теста `TestPKI.CRLURL` (по умолчанию — пустой список; `ServeCRL` подменяет) | `testkit.PKI`, `testkit.StepCAConfig` |
| staging, prod | `http://alveola:9090/pki/device.crl` | `deploy/staging/install.sh` (подстановка `@CRL_URL@` в `ca.json`) |

Поведение 5.8.6 (проверено): кэш списка обновляется не чаще раза в минуту
(меньший `crl_cache.refresh_interval` поднимается до минуты), после первого
обновления список запрашивается и при подключениях; без доступного списка
подключение отклоняется (`bad_certificate`). Поэтому список отдают обе
реплики приложения, а окно до обновления кэша закрывает запрет
идентификатора клиента, который приложение ставит при отзыве через HTTP API
(`POST /api/v5/banned`, срок `provisioning.revocation_ban_ttl`, не меньше
90 с). Сертификат без `crlDistributionPoints` OTP проверяет по уже
закэшированному списку его издателя, а пока кэш пуст — отклоняет: центр
выпускает сертификаты только с адресом (`deploy/step-ca/device.tpl`).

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

С R1.1.6 тот же hook сначала проверяет сертификат сессии по реестру
(`internal/device/provisioning/adapter/brokerhook`): имя пользователя —
MD5 сертификата; отозванный, истёкший или чужой сертификат — `deny` на
публикацию и подписку, выпущенный — подтверждается (ISSUED → ACTIVE, конец
окна перекрытия прежнего сертификата при ротации).

| Окружение | Адрес hook | Где задан |
|---|---|---|
| dev (`deploy/compose`, приложение — `make run`) | `http://host.docker.internal:9090/broker/authz` | `emqx.conf` |
| тесты (`testkit.EMQX`) | сервер теста на машине, где он запущен | `EMQX_AUTHORIZATION__SOURCES__1__URL` |
| staging | `http://alveola:9090/broker/authz` | `EMQX_AUTHORIZATION__SOURCES__1__URL` (`deploy/staging/emqx.yaml`) |

Если приложение не отвечает (не запущено, тайм-аут 1 с), брокер считает
ответ `ignore` и пишет в свой журнал `http_server_query_failed`: приём
продолжается, а штатный отказ отбрасывает конвейер, повторяющий ту же
проверку.

## Вебхук присутствия (R1.2.5)

Правило `device_presence` движка правил выбирает события
`$events/client_connected` и `$events/client_disconnected` и действием
`http:alveola_presence` (коннектор `alveola_presence`) отправляет их на тот
же служебный слушатель приложения: `POST /broker/presence`
(`internal/device/runtime/adapter/brokerpresence`). Device Runtime считает
подключение признаком живости, а отключение, закрытое самим устройством
(`normal`, `ssl_closed`, `tcp_closed`), — штатным: состояние «нет связи» с
причиной `CLEAN_DISCONNECT` без тревоги и 10 минут на возврат, после них —
`NOT_RETURNED_AFTER_MAINTENANCE` и тревога. Ответ 503 (Redis недоступен)
брокер повторяет из буфера действия; счётчики — `actions.http.alveola_presence`
в `GET /api/v5/actions` брокера.

| Окружение | Адрес коннектора | Где задан |
|---|---|---|
| dev | `http://host.docker.internal:9090` | `emqx.conf` |
| тесты (`testkit.EMQX`) | сервер теста; обработчик — `EMQXBroker.Presence` | `EMQX_CONNECTORS__HTTP__ALVEOLA_PRESENCE__URL` |
| staging | `http://alveola:9090` | `EMQX_CONNECTORS__HTTP__ALVEOLA_PRESENCE__URL` (`deploy/staging/emqx.yaml`) |

Служебный слушатель не проверяет, кто вызывает вебхук, — как и
авторизационный hook: вход на порт ограничивает NetworkPolicy чарта
(`networkPolicy.brokerHookFrom`). В dev порт 9090 открыт на машине
разработчика.

## Подключение тестового устройства вручную

```sh
make up && make migrate && make run          # make up выпускает PKI dev (make dev-pki)
go run ./cmd/alveola device import --file batch.csv                  # → device_id
go run ./test/devicesim -device <device_id> -serial ALV-0001 -count 3
```

Симулятор выпускает заводской сертификат заводским центром стенда,
получает операционный первичным выпуском (`POST /devices/bootstrap`,
`https://localhost:8443`) и публикует показания в `mqtts://localhost:8883`.
Публикация в чужой топик (`devices/<другой id>/telemetry`) отклоняется
кодом `0x87` (Not authorized) в PUBACK. Тем же кодом с R0.6.1 отклоняется
публикация отвязанного устройства и устройства приостановленной
организации (при запущенном приложении).
