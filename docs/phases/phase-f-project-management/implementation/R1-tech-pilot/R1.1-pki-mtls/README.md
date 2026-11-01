# R1.1 — PKI устройств и mTLS (EPIC-3)

**Релиз:** [R1 — завершение технического пилота](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R1.1.1](R1.1.1-step-ca.md) | step-ca: корневой центр офлайн, промежуточный со сроком 1 год; резервная копия материала отдельной строкой плана восстановления | Цепочка выпущена; процедура восстановления описана в runbook | [R1.0.3](../R1.0-decisions/R1.0.3-firmware-stack.md) | R-15, `13a`, раздел 11.1 |
| [R1.1.2](R1.1.2-device-endpoint.md) | Отдельная точка входа `device.alveola.ru` с mTLS passthrough на Device Provisioning | Bootstrap по заводскому сертификату проходит, токен не требуется | [R1.1.1](R1.1.1-step-ca.md) | Р-9 |
| [R1.1.3](R1.1.3-issue-certificate.md) | Выпуск операционного сертификата, привязанного к `device_id` | Устройство получает сертификат при первом включении | [R1.1.2](R1.1.2-device-endpoint.md) | US-301, FR-13 |
| [R1.1.4](R1.1.4-emqx-mtls-only.md) | EMQX: приём только по сертификату; аутентификация по токену отключается | US-301 принят; подключение без сертификата отклоняется | [R1.1.3](R1.1.3-issue-certificate.md) | US-301, NFR-SEC-1 |
| [R1.1.5](R1.1.5-revocation-crl.md) | Отзыв: отвязка отзывает сертификат, разрывает сессию; CRL доставляется на брокер; отказ в подключении ≤ 60 с от записи в список отзыва | US-303 принят; задержка измерена как поведение, а не факт записи | [R1.1.4](R1.1.4-emqx-mtls-only.md) | US-303, FR-17, FR-17a, FR-17b, NFR-SEC-5 |
| [R1.1.6](R1.1.6-certificate-rotation.md) | Ротация: сертификат ≤ 90 дней, обновление за 14 дней, прежний отзывается с причиной `SUPERSEDED` | US-304 принят | [R1.1.5](R1.1.5-revocation-crl.md) | US-304, FR-17c |
| [R1.1.7](R1.1.7-migrate-devices-to-certs.md) | **Поток П:** перевод тестовых устройств с токена на сертификаты | Все устройства пилота работают по mTLS | [R1.1.4](R1.1.4-emqx-mtls-only.md) | — |

## Контрольная точка и примечания

**КТ-R1.1:** gate технического пилота по идентичности — устройство
предъявляет только сертификат, отзыв фактически прекращает передачу.

Три иерархии PKI (R1.1.1): корень устройств — только центр step-ca
(операционные сертификаты), заводской корень — заводские сертификаты
станции производства, корень серверов — точка входа и брокер (якорь
доверия прошивки). Брокер EMQX 5.8.6 назначение ключа клиента не
проверяет, поэтому иерархии не смешиваются.

### Как убедиться, что КТ-R1.1 достигнута: автоматически

Предусловия: выполнены R1.1.1–R1.1.7, Docker запущен. Из корня
репозитория — полный набор (`make test-integration`, `make
test-isolation`, `make firmware-test`) либо точечно:

| Свойство | Тест | Пакет |
|---|---|---|
| Цепочка PKI, профиль заводского и операционного сертификата | `TestDev_*`, `TestFactoryCert_*`, `TestSign_*`, `TestCRL` | `./deploy/pki/`, `./internal/device/provisioning/adapter/stepca/` |
| Точка входа: только сертификат, своя иерархия на операцию (Р-9) | `TestEndpoint_TC_NFR_SEC1_01_CertificateRequired`, `TestEndpoint_ChainPerOperation`, `TestServe_DeviceEndpoint` | `./internal/device/provisioning/adapter/httpin/`, `./cmd/alveola/` |
| US-301, FR-13: выпуск по заводскому, CN = `device_id`, правила повторного выпуска | `TestServe_US301_Bootstrap`, `TestIssue_*` | `./cmd/alveola/`, `./internal/device/provisioning/app/` |
| US-301, NFR-SEC-1: брокер — только mTLS, идентичность из CN | `TestBroker_US301_CertificateOnly`, `TestBroker_ClientIDFromCertificate`, `TestBroker_DeviceTopicsOnly` | `./deploy/emqx/` |
| **US-303, FR-17a, NFR-SEC-5: отвязка отзывает, сессия разорвана, повторное подключение отклонено ≤ 60 с (измеряется)** | `TestServe_TC_FR17a_01_UnbindRevokes`, `TestBroker_RevokedCertificateRefusedByCRL`, `TestBroker_BanAndKick`, `TestRevoke_*` | `./cmd/alveola/`, `./deploy/emqx/`, `./internal/device/provisioning/app/` |
| US-304, FR-17c: ротация на новый ключ, повтор — тот же сертификат, сессия не рвётся, прежний — SUPERSEDED | `TestServe_US304_Rotation`, `TestRotate_*` | `./cmd/alveola/`, `./internal/device/provisioning/app/` |
| Строка И-10 (роль выпуска, список отзыва) | `TestStep9_ServiceAccessRegistry/И-10` | `./test/isolation/` |
| Прошивка: запрос на сертификат, разбор ответа, расписание ротации, операнды DS | `make firmware-test`, `TestFirmwareGoldenBootstrapResponse` | `firmware/alveola-device/components/*/test`, `./internal/device/provisioning/adapter/httpin/` |

```sh
go test -tags=integration -count=1 -v -run 'TestServe_(TC_FR17a_01|US304|US301)' ./cmd/alveola/
go test -tags=integration -count=1 -v -run 'TestBroker_' ./deploy/emqx/
```

Измерение NFR-SEC-5 печатает `TestServe_TC_FR17a_01_UnbindRevokes`:
«сессия разорвана через … после отвязки», «повторное подключение
отклонено через … после отвязки» (при реализации — 0,2 с и 1,2 с: запрет
идентификатора клиента), «после запрета: … revoked certificate» (слой
списка отзыва, EMQX обновляет кэш не чаще раза в минуту — измерено 59 с
без запрета).

### Как убедиться, что КТ-R1.1 достигнута: сквозной сценарий вручную (staging)

Предусловия: staging развёрнут с R1.1.1–R1.1.7 (`deploy/staging/install.sh`
с `PKI_DIR`, затем образ), устройство-образец переведено по процедуре
[R1.1.7](R1.1.7-migrate-devices-to-certs.md), раздел 4.8 (либо симулятор
`test/devicesim` с заводским центром стенда).

| № | Шаг | Ожидается |
|---|---|---|
| 1 | Устройство включается | В его журнале — `/devices/bootstrap: сертификат получен`, `MQTT: подключено`; без сертификата `openssl s_client -connect mqtt.staging.alveola.ru:8883` — `alert certificate required` |
| 2 | Владелец привязывает устройство кодом | Показания видны в веб-клиенте; в реестре сертификат `ACTIVE` |
| 3 | Владелец отвязывает устройство | В течение секунды — разрыв сессии (журнал устройства), переподключение — CONNACK 0x8A; `GET /api/v5/banned` брокера — запрет `device_id`; в реестре — `REVOKED`/`UNBOUND` |
| 4 | Через `provisioning.revocation_ban_ttl` (5 мин) | Переподключение тем же сертификатом — отказ TLS `revoked certificate` (список отзыва): **отзыв фактически прекращает передачу** |
| 5 | Устройство перезагружается | Непривязанное — новый первичный выпуск проходит (R1.1.3); после привязки новым кодом показания идут снова |
| 6 | Ротация (staging с `provisioning.certificate_ttl` меньше 14 суток) | `/devices/certificate/rotate: сертификат получен`, сессия переключается без потери показаний; прежний — `PENDING_SUPERSEDE`, после задания (≤ 1 ч) — `REVOKED`/`SUPERSEDED` |

Не проверено при реализации (нет стенда и плат): шаги 1–6 на staging и на
плате; автоматические тесты выше проверяют тот же путь на контейнерах
(step-ca, EMQX, PostgreSQL, процесс `serve`) и симуляторе.
