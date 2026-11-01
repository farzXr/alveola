/*
 * alveola_core — логика прошивки тестового устройства, не зависящая от
 * ESP-IDF (R0.3.10): разбор ответа датчика SCD41 и тела публикаций MQTT;
 * обмен с точкой входа устройств и расписание ротации (R1.1.7).
 *
 * Компонент собирается и в ESP-IDF, и на машине разработчика (host test:
 * test/host_test.c, make -C test). Поэтому здесь нет ни FreeRTOS, ни
 * драйверов: только стандартный C11.
 */
#ifndef ALVEOLA_CORE_H
#define ALVEOLA_CORE_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

/* Адрес SCD41 на шине I2C (Sensirion, datasheet SCD4x, раздел 3.5). */
#define SCD4X_I2C_ADDR 0x62

/* Команды SCD4x (16 бит, старший байт первым; datasheet, раздел 3.5). */
#define SCD4X_CMD_START_PERIODIC 0x21B1
#define SCD4X_CMD_STOP_PERIODIC 0x3F86
#define SCD4X_CMD_READ_MEASUREMENT 0xEC05
#define SCD4X_CMD_GET_DATA_READY 0xE4B8

/* Ответ read_measurement: три слова по 2 байта, за каждым байт CRC. */
#define SCD4X_MEASUREMENT_LEN 9

/* Показание датчика в единицах контракта (06-data-contracts.md, раздел 3.1). */
typedef struct {
    float co2_ppm;
    float temperature_c;
    float humidity_pct;
} alveola_reading_t;

/* Коды результата. */
typedef enum {
    ALVEOLA_OK = 0,
    ALVEOLA_ERR_CRC = 1,      /* байт CRC не совпал: помеха на шине */
    ALVEOLA_ERR_NO_DATA = 2,  /* CO2 = 0: датчик ещё не готов (первые 5 с) */
    ALVEOLA_ERR_BUFFER = 3,   /* буфер вывода мал */
    ALVEOLA_ERR_FORMAT = 4,   /* ответ сервера не разбирается (R1.1.7) */
} alveola_err_t;

/* CRC-8 Sensirion: полином 0x31, начальное значение 0xFF (datasheet,
 * раздел 3.11). */
uint8_t alveola_scd4x_crc(const uint8_t *data, size_t len);

/* Разбирает 9 байт ответа read_measurement в показание. */
alveola_err_t alveola_scd4x_decode(const uint8_t raw[SCD4X_MEASUREMENT_LEN], alveola_reading_t *out);

/* Готовность измерения по ответу get_data_ready_status (слово + CRC):
 * младшие 11 бит слова не нулевые — данные готовы. */
alveola_err_t alveola_scd4x_data_ready(const uint8_t raw[3], bool *ready);

/*
 * Тело публикации в devices/{device_id}/telemetry — формат, который
 * разбирает конвейер приёма (internal/telemetry/ingestion/adapter/mqtt,
 * R0.3.4):
 *
 *   {"measured_at":1790845200000,"co2_ppm":640.5,"temperature_c":22.4,
 *    "humidity_pct":45.1,"firmware_version":"0.1.0","buffered":false}
 *
 * measured_at_ms < 0 — часы устройства не синхронизированы (SNTP), поле
 * не передаётся: опорное время всё равно received_at.
 * Возвращает длину строки без завершающего нуля либо -1, если буфер мал.
 */
int alveola_telemetry_json(char *buf, size_t size, const alveola_reading_t *r,
                           int64_t measured_at_ms, const char *firmware_version, bool buffered);

/*
 * Тело признака живости devices/{device_id}/heartbeat (DeviceHeartbeat.avsc,
 * 06-data-contracts.md, раздел 3.3a; FR-18a): device_id и received_at
 * проставляет платформа.
 *
 *   {"sent_at":1790845200000,"firmware_version":"0.1.0","uptime_sec":3600,"rssi_dbm":-61}
 *
 * sent_at_ms < 0 — часы не синхронизированы, поле не передаётся;
 * rssi_dbm == 0 — уровень сигнала неизвестен, поле не передаётся.
 */
int alveola_heartbeat_json(char *buf, size_t size, int64_t sent_at_ms, const char *firmware_version,
                           int64_t uptime_sec, int rssi_dbm);

/* ---- Выпуск и ротация операционного сертификата (R1.1.7, enroll.c) ----
 *
 * Обмен с точкой входа устройств device.<домен> (контракт bootstrapDevice
 * и rotateDeviceCertificate, R1.1.3, R1.1.6): тело запроса — запрос на
 * сертификат в PEM, закодированный base64 (format: byte), ответ —
 * DeviceBootstrapResponse. Разбор и расписание — здесь, без ESP-IDF:
 * проверяются на машине разработчика.
 */

/* Окно ротации: за 14 суток до истечения (FR-17c; 10f/03, thresholdRule) —
 * то же значение проверяет точка входа (раньше — 409). */
#define ALVEOLA_ROTATION_WINDOW_SEC (14LL * 24 * 3600)

/* Сертификат, истекающий в expires_at (с UTC), пора ротировать в момент
 * now: до истечения не больше окна. */
bool alveola_rotation_due(int64_t expires_at, int64_t now);

/* Разбор момента RFC 3339 (ответ expiresAt: «2026-12-31T23:59:59Z»,
 * дробные секунды и смещение «+03:00» допускаются) в секунды Unix.
 * Возвращает ALVEOLA_OK либо ALVEOLA_ERR_FORMAT. */
alveola_err_t alveola_parse_rfc3339(const char *s, int64_t *unix_sec);

/* Тело запроса выпуска и ротации: {"csr":"<base64 PEM>"}. Возвращает длину
 * без завершающего нуля либо -1, если буфер мал. */
int alveola_csr_body_json(char *buf, size_t size, const char *csr_pem);

/* Значение строкового поля key объекта JSON верхнего уровня, с разбором
 * экранирования (\n в PEM, \", \/, \uXXXX для ASCII). Возвращает длину
 * значения без завершающего нуля; -1 — поля нет или оно не строка; -2 —
 * буфер мал или экранирование неверно. Вложенные объекты ответа точки
 * входа не содержит — полного разборщика JSON прошивке не нужно. */
int alveola_json_string(const char *json, const char *key, char *out, size_t size);

/* Ключ идемпотентности: UUID версии 4 из 16 случайных байт, 36 символов и
 * завершающий ноль. */
void alveola_uuid4(const uint8_t rnd[16], char out[37]);

/* Ответ выпуска и ротации (DeviceBootstrapResponse), поля, которые нужны
 * прошивке. Буферы — в структуре: сертификат с цепочкой — до 4 КБ. */
typedef struct {
    char device_id[40];
    char certificate_pem[4096];
    char mqtt_endpoint[128];
    int64_t expires_at;
} alveola_enrollment_t;

/* Разбирает ответ точки входа. ALVEOLA_ERR_FORMAT — нет обязательного поля
 * или срок не разбирается; ALVEOLA_ERR_BUFFER — поле длиннее буфера. */
alveola_err_t alveola_parse_enrollment(const char *json, alveola_enrollment_t *out);

/* ---- Обновление прошивки по воздуху (R1.2.2, ota.c) ----
 *
 * Обмен с сервером OTA точки входа устройств (R1.2.1; контракт
 * checkFirmwareUpdate, downloadFirmwareImage, reportFirmwareUpdate) и
 * решения прошивки: принять ли предложение, сходится ли образ с ним, что
 * делать после перезагрузки в новый образ. Запись во flash, проверка
 * подписи и откат — ESP-IDF (main/ota.c); здесь — только решения.
 */

/* Версия прошивки MAJOR.MINOR.PATCH (PROJECT_VER, esp_app_desc_t.version). */
typedef struct {
    int major;
    int minor;
    int patch;
} alveola_version_t;

/* Разбор строгой версии: три десятичных числа без ведущих нулей, как у
 * сервера (domain.ParseVersion). ALVEOLA_ERR_FORMAT — иначе. */
alveola_err_t alveola_version_parse(const char *s, alveola_version_t *out);

/* -1, 0, 1: a меньше, равна, больше b. */
int alveola_version_cmp(const alveola_version_t *a, const alveola_version_t *b);

/* Значение целочисленного поля key объекта JSON верхнего уровня.
 * ALVEOLA_ERR_FORMAT — поля нет или оно не целое число. */
alveola_err_t alveola_json_int(const char *json, const char *key, int64_t *out);

/* Предложение обновления (FirmwareUpdate контракта). */
typedef struct {
    char release_id[40];
    char version[32];
    int64_t secure_version;
    int64_t size_bytes;
    char sha256[65];
    char image_path[160];
} alveola_offer_t;

/* Разбор ответа 200 checkFirmwareUpdate. ALVEOLA_ERR_FORMAT — нет поля,
 * версия не MAJOR.MINOR.PATCH, sha256 не 64 шестнадцатеричные цифры,
 * путь образа не на точке входа (/api/v1/…). */
alveola_err_t alveola_parse_offer(const char *json, alveola_offer_t *out);

/* Решение по предложению и по образу. */
typedef enum {
    ALVEOLA_OTA_ACCEPT = 0,
    /* Версия предложения не выше работающей: понижение и повтор не
     * ставятся (вторая линия после сервера, третья — загрузчик). */
    ALVEOLA_OTA_NOT_NEWER = 1,
    /* secure_version ниже значения eFuse: загрузчик такой образ не
     * запустит (anti-rollback, R1.0.3, раздел 4.6.1). */
    ALVEOLA_OTA_SECURE_VERSION = 2,
    /* Образ больше прикладной партиции. */
    ALVEOLA_OTA_TOO_LARGE = 3,
    /* Описание приложения в скачиваемом образе не совпадает с
     * предложением (версия или secure_version). */
    ALVEOLA_OTA_MISMATCH = 4,
} alveola_ota_verdict_t;

/* Принять ли предложение o прошивке версии running при eFuse
 * secure_version efuse_sv и партиции partition_size байт. */
alveola_ota_verdict_t alveola_ota_check_offer(const char *running, const alveola_offer_t *o, uint32_t efuse_sv,
                                              int64_t partition_size);

/* Сходится ли описание приложения из начала скачиваемого образа
 * (img_version, img_secure_version) с предложением o и eFuse. */
alveola_ota_verdict_t alveola_ota_check_image(const alveola_offer_t *o, const char *img_version,
                                              uint32_t img_secure_version, uint32_t efuse_sv);

/* Имя решения для журнала и причины отчёта (NOT_NEWER, …). */
const char *alveola_ota_verdict_name(alveola_ota_verdict_t v);

/* Тело отчёта reportFirmwareUpdate:
 *   {"releaseId":"…","outcome":"succeeded"}
 *   {"releaseId":"…","outcome":"failed","reason":"ESP_ERR_OTA_VALIDATE_FAILED"}
 * outcome — succeeded, failed, rolledBack; reason NULL или пустая — поля
 * нет, длиннее 200 символов — обрезается. Возвращает длину либо -1. */
int alveola_firmware_report_json(char *buf, size_t size, const char *release_id, const char *outcome,
                                 const char *reason);

/* Что делать после загрузки (решение по состоянию образа и записи о
 * незавершённом обновлении в NVS). */
typedef enum {
    /* Обычная загрузка: ничего. */
    ALVEOLA_BOOT_NORMAL = 0,
    /* Новый образ ждёт самопроверки (ESP_OTA_IMG_PENDING_VERIFY): после
     * подключения к брокеру и подтверждённой публикации — подтвердить
     * образ, затем отчёт succeeded (если обновление было по выкату). */
    ALVEOLA_BOOT_CONFIRM = 1,
    /* Обновление было, но работает прежняя версия: загрузчик откатил
     * образ (сброс до самопроверки, отказ загрузки) — отчёт rolledBack. */
    ALVEOLA_BOOT_ROLLED_BACK = 2,
} alveola_boot_t;

/* pending_verify — образ в состоянии PENDING_VERIFY; pending_version —
 * версия незавершённого обновления из NVS (NULL или пустая — его нет);
 * running — версия работающего образа. */
alveola_boot_t alveola_ota_boot(bool pending_verify, const char *pending_version, const char *running);

/* ---- Команды платформы (R1.2.3, command.c) ----
 *
 * Тело команды devices/{device_id}/commands и подтверждения
 * devices/{device_id}/commands/ack (06-data-contracts.md, раздел 3.4a;
 * FR-19, FR-19a). Эталоны — test/golden_command.json и
 * golden_command_ack.json: их же порождает и разбирает Device Runtime
 * (internal/device/runtime/domain).
 *
 *   {"command_id":"…","kind":"SET_TELEMETRY_INTERVAL","telemetry_interval_sec":60,"expires_at":1790931600000}
 *   {"command_id":"…","status":"APPLIED","telemetry_interval_sec":60}
 *   {"command_id":"…","status":"FAILED","error":"INTERVAL_RANGE"}
 */

/* Границы интервала передачи показаний (FR-18). */
#define ALVEOLA_INTERVAL_MIN_SEC 10
#define ALVEOLA_INTERVAL_MAX_SEC 3600

typedef struct {
    char command_id[40];
    char kind[32];
    int64_t telemetry_interval_sec; /* 0 — поля нет */
    int64_t expires_at;             /* мс UTC; 0 — поля нет */
} alveola_command_t;

/* Разбор тела команды. ALVEOLA_ERR_FORMAT — нет command_id или kind. */
alveola_err_t alveola_parse_command(const char *json, alveola_command_t *out);

/* Решение устройства по команде в момент now_ms (мс UTC; < 0 — часы не
 * синхронизированы, срок не проверяется): NULL — применить, интервал — в
 * *interval_sec; иначе — код отказа для подтверждения (EXPIRED,
 * UNSUPPORTED_KIND, INTERVAL_RANGE). */
const char *alveola_command_decide(const alveola_command_t *c, int64_t now_ms, int *interval_sec);

/* Тело подтверждения: error == NULL — APPLIED с interval_sec, иначе
 * FAILED с кодом. Возвращает длину либо -1, если буфер мал. */
int alveola_command_ack_json(char *buf, size_t size, const char *command_id, const char *error, int interval_sec);

/* ---- Буфер показаний при потере связи (R1.2.4, buffer.c) ----
 *
 * FR-18b: устройство сохраняет показания в собственной памяти при потере
 * связи и передаёт их после восстановления с отметкой «из буфера» — не
 * меньше 2 часов при интервале 30 с (US-404 — час, 120 показаний).
 * Кольцо в ОЗУ: при переполнении вытесняется самое старое показание
 * (свежие данные ценнее), счётчик вытесненных — для журнала. Буфер
 * переживает обрыв связи, но не пропадание питания (раздел 4.6 R1.2.4).
 */

/* Ёмкость: 2 ч при 30 с (FR-18b). */
#define ALVEOLA_BUFFER_CAPACITY 240

typedef struct {
    alveola_reading_t reading;
    int64_t measured_at_ms; /* < 0 — часы не синхронизированы */
} alveola_buffered_t;

typedef struct {
    alveola_buffered_t items[ALVEOLA_BUFFER_CAPACITY];
    size_t head;  /* индекс самого старого */
    size_t count;
    uint32_t dropped; /* вытеснено при переполнении */
} alveola_buffer_t;

void alveola_buffer_init(alveola_buffer_t *b);

/* Добавляет показание; при полном буфере вытесняет самое старое. */
void alveola_buffer_push(alveola_buffer_t *b, const alveola_reading_t *r, int64_t measured_at_ms);

/* Самое старое показание без извлечения; false — буфер пуст. Извлекается
 * только после подтверждения брокером (alveola_buffer_pop): показание,
 * публикация которого оборвалась, не теряется. */
bool alveola_buffer_peek(const alveola_buffer_t *b, alveola_buffered_t *out);

/* Извлекает самое старое показание. */
void alveola_buffer_pop(alveola_buffer_t *b);

size_t alveola_buffer_count(const alveola_buffer_t *b);

/* Код причины CONNACK временного отказа: 0x89 (сервер занят) — EMQX с 5.8.8
 * отвечает им на повторное подключение, пока завершает прежнюю регистрацию
 * клиента. Не отзыв: устройство подключается снова. 0x8A — запрет. */
bool alveola_connack_temporary(unsigned reason_code);

#ifdef __cplusplus
}
#endif

#endif /* ALVEOLA_CORE_H */
