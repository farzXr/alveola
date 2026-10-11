/*
 * alveola_core — логика прошивки тестового устройства, не зависящая от
 * ESP-IDF (R0.3.10): разбор ответа датчика SCD41 и тела публикаций MQTT.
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

#ifdef __cplusplus
}
#endif

#endif /* ALVEOLA_CORE_H */
