# R1.2 — Обновление по воздуху и команды (EPIC-3)

**Релиз:** [R1 — завершение технического пилота](../README.md)  
**Оглавление:** [../../README.md](../../README.md)

## Задачи этапа

Выполняются сверху вниз; столбец «Зависит от» перечисляет задачи, которые обязаны быть завершены раньше.

| ID | Задача | Результат | Зависит от | Трассировка |
|---|---|---|---|---|
| [R1.2.1](R1.2.1-ota-server.md) | Сервер OTA: публикация подписанного образа, запрет понижения версии, выкат по группам устройств | Серверная часть US-307 | [R1.0.3](../R1.0-decisions/R1.0.3-firmware-stack.md) | US-307, FR-19b |
| [R1.2.2](R1.2.2-secure-boot-flash-encryption.md) | **Поток П:** проверка подписи загрузчиком, Secure Boot v2 и Flash Encryption | US-307 и US-308 приняты на физическом устройстве | [R1.2.1](R1.2.1-ota-server.md) | US-307, US-308, FR-19c |
| [R1.2.3](R1.2.3-interval-command.md) | Асинхронная команда смены интервала; топик подтверждений; запрошенное и подтверждённое значения раздельно | US-309 принят | [R1.1.4](../R1.1-pki-mtls/R1.1.4-emqx-mtls-only.md) | US-309, FR-19, FR-19a (Should) |
| [R1.2.4](R1.2.4-buffered-readings.md) | Показания «из буфера» после восстановления связи не порождают тревог по устаревшим значениям | US-404 принят | [R1.1.4](../R1.1-pki-mtls/R1.1.4-emqx-mtls-only.md) | US-404, FR-18b (Should) |
| [R1.2.5](R1.2.5-device-presence.md) | Присутствие устройства в брокере: вебхук EMQX о подключении и отключении, `device.presence` с причинами `CLEAN_DISCONNECT` и `NOT_RETURNED_AFTER_MAINTENANCE` | Устройство, не вернувшееся после обновления прошивки, порождает тревогу с причиной «не вернулось после обслуживания»; штатное отключение отличается от потери связи | [R1.1.4](../R1.1-pki-mtls/R1.1.4-emqx-mtls-only.md), [R1.2.1](R1.2.1-ota-server.md) | FR-16, FR-23, FR-19b |

## Контрольная точка и примечания

**КТ-R1.2** (синхронизация с потоком П, `17-implementation-plan.md`,
раздел 0.3): обновление прошивки по воздуху и защита ключа — подписанный
образ доходит до устройства, загрузчик проверяет подпись, понижение версии
невозможно, выкат по группам останавливается на отказах, ключ устройства
не читается с flash; устройство, не вернувшееся после обновления,
порождает тревогу, а штатная перезагрузка — нет. Команды и буфер
показаний (R1.2.3, R1.2.4) в КТ не входят, но проверяются тем же стендом.

Серверная часть и решения прошивки проверяются автоматически; прошивка
на плате с Secure Boot v2 и Flash Encryption (R1.2.2, тесты 1–9 чек-листа
R1.0.3) — только вручную, и на эталонной копии **не проверена**: платы
нет.

### Как убедиться, что КТ-R1.2 достигнута: автоматически

Предусловия: выполнены R1.2.1–R1.2.5, Docker запущен. Из корня
репозитория — полный набор (`make test-integration`, `make
test-isolation`, `make test-contract`, `make firmware-test`, `make
firmware-build`) либо точечно:

| Свойство | Тест | Пакет |
|---|---|---|
| Подпись Secure Boot v2 (формат `espsecure.py`), версия и `secure_version` из образа, запрет понижения | `TestInspectImage_*`, `TestCheckDowngrade`, `TestPublish_SignatureAndDowngrade` | `./internal/device/provisioning/domain/`, `./internal/device/provisioning/app/ota/` |
| Выкат по группам и доле парка, остановка на отказах, попытки | `TestDecideOffer`, `TestBucket`, `TestRollout_Groups`, `TestRollout_StopsOnFailures`, `TestRollout_Attempts` | там же |
| **US-307 сквозь serve: публикация, выкат, проверка, загрузка и отчёт устройства по операционному сертификату** | `TestServe_US307_FirmwareUpdate`, `TestFirmware_*` | `./cmd/alveola/`, `./internal/device/provisioning/adapter/httpin/` |
| Прошивка: предложение, проверка образа, подтверждение после первого подключения, откат | `make firmware-test` (`test_parse_offer`, `test_check_offer`, `test_boot`), `TestFirmwareGoldenOTA` | `firmware/alveola-device/components/alveola_core/test`, `./internal/device/provisioning/adapter/httpin/` |
| Сборка обеих конфигураций (dev; release с Secure Boot v2 и Flash Encryption) | `make firmware-build` | — |
| **Штатная перезагрузка — без тревоги; не вернувшееся за 10 минут — тревога «не вернулось после обслуживания»** | `TestServe_R125_CleanDisconnect`, `TestPresence_NotReturnedAfterMaintenance`, `TestMonitoring_NotReturnedAfterMaintenance`, `TestCleanDisconnect` | `./cmd/alveola/`, `./internal/device/runtime/...`, `./internal/monitoring/adapter/bus/` |
| US-309: команда смены интервала (с ней же — TC-FR19-01, TC-FR19-02) | `TestServe_US309_IntervalCommand`, `TestCommand_*` | `./cmd/alveola/`, `./internal/device/runtime/app/commands/` |
| US-404: показания из буфера без тревог по устаревшим значениям | `TestServe_US404_BufferedReadings`, `TestRun_BuffersDuringOutage` | `./cmd/alveola/`, `./test/devicesim/sim/` |
| Строки И-8 и И-10 (команды, таблицы прошивки) | `TestStep9_ServiceAccessRegistry` | `./test/isolation/` |

```sh
go test -tags=integration -count=1 -v -run 'TestServe_(US307|US309|US404|R125)' ./cmd/alveola/
go test -tags=integration -count=1 -v ./internal/device/provisioning/app/ota/
make firmware-test firmware-build
```

### Как убедиться, что КТ-R1.2 достигнута: сквозной сценарий вручную (стенд с платой)

Предусловия: стенд dev (`make dev-up`, `make dev-firmware-keys`, `make
run`) либо staging с бакетом прошивки (`firmware.enabled`); плата
ESP32-S3, прошитая release-сборкой по процедуре
[R1.2.2](R1.2.2-secure-boot-flash-encryption.md) (Secure Boot v2 и Flash
Encryption включены, eFuse прожжены), привязана к организации.

| № | Шаг | Ожидается |
|---|---|---|
| 1 | `espefuse.py summary` по плате | `SECURE_BOOT_EN = True`, `SPI_BOOT_CRYPT_CNT` нечётный, ключ блока eFuse не читается (`?? ?? …`) |
| 2 | Чтение flash `esptool.py read_flash` и поиск закрытого ключа устройства | Содержимое зашифровано, ключа нет (US-308) |
| 3 | Сборка версии выше текущей (`FIRMWARE_IDF_ARGS="-D PROJECT_VER=0.3.1"`), `make firmware-sign`, `alveola firmware publish --file dist/firmware/app-signed.bin` | Релиз опубликован; образ, подписанный чужим ключом, и версия ниже опубликованной — отказ |
| 4 | `alveola firmware rollout start --version 0.3.1 --devices <device_id>` | В течение `CONFIG_ALVEOLA_OTA_CHECK_HOURS` (для проверки — малое значение) устройство скачивает образ, в журнале — «образ 0.3.1 записан, перезагрузка» |
| 5 | Во время перезагрузки — `GET …/devices/{id}/status` | `offline`, `reason: cleanDisconnect`; тревоги нет |
| 6 | После перезагрузки | Устройство подключено (`online`), `alveola firmware rollout status` — устройство `SUCCEEDED`; загрузчик принял подпись |
| 7 | Образ, подписанный другим ключом, записанный вручную в OTA-раздел | Загрузчик отказывает, устройство остаётся на прежнем образе (откат) |
| 8 | Публикация заведомо неработающей версии (падает до подключения к брокеру) | Откат на прежний образ, отчёт `ROLLED_BACK`; при `--max-failures 1` выкат — `PAUSED` |
| 9 | Повтор шагов 3–4 со следующей версией; плата обесточена в момент перезагрузки (после «образ … записан, перезагрузка» в журнале) и не включается 10 минут | Через 10 минут — `reason: notReturnedAfterMaintenance` и тревога «Устройство не вернулось после перезагрузки или обновления» в журнале и письме |
