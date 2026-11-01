/*
 * Тесты alveola_core на машине разработчика (R0.3.10): make -C test.
 *
 * Без фреймворка: компонент — чистый C11, и проверке достаточно
 * сравнения значений. Эталонные тела публикаций лежат в golden_*.json —
 * те же файлы читает тест симулятора на Go (test/devicesim/sim) и
 * разбирает декодером конвейера приёма: формат прошивки и сервера
 * сверяется одним эталоном.
 */
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "alveola_core.h"

static int failures;

#define CHECK(cond)                                                              \
    do {                                                                         \
        if (!(cond)) {                                                           \
            fprintf(stderr, "%s:%d: не выполнено: %s\n", __FILE__, __LINE__, #cond); \
            failures++;                                                          \
        }                                                                        \
    } while (0)

/* golden читает эталон без завершающего перевода строки. */
static void golden(const char *name, char *out, size_t size)
{
    char path[512];
    snprintf(path, sizeof path, "%s/%s", GOLDEN_DIR, name);
    FILE *f = fopen(path, "r");
    if (f == NULL) {
        fprintf(stderr, "нет эталона %s\n", path);
        exit(2);
    }
    size_t n = fread(out, 1, size - 1, f);
    fclose(f);
    while (n > 0 && (out[n - 1] == '\n' || out[n - 1] == '\r')) {
        n--;
    }
    out[n] = '\0';
}

/* word записывает слово и его CRC — так, как отвечает датчик. */
static void word(uint8_t *dst, uint16_t v)
{
    dst[0] = (uint8_t)(v >> 8);
    dst[1] = (uint8_t)(v & 0xFF);
    dst[2] = alveola_scd4x_crc(dst, 2);
}

static void test_crc(void)
{
    /* Пример из datasheet SCD4x, раздел 3.11: CRC(0xBEEF) = 0x92. */
    const uint8_t beef[] = {0xBE, 0xEF};
    CHECK(alveola_scd4x_crc(beef, 2) == 0x92);
}

static void test_decode(void)
{
    uint8_t raw[SCD4X_MEASUREMENT_LEN];
    word(&raw[0], 500);    /* CO2 500 ppm */
    word(&raw[3], 0x6666); /* -45 + 175 * 26214 / 65535 = 25,0 °C */
    word(&raw[6], 0x8000); /* 100 * 32768 / 65535 = 50,0 % */
    alveola_reading_t r;
    CHECK(alveola_scd4x_decode(raw, &r) == ALVEOLA_OK);
    CHECK(fabsf(r.co2_ppm - 500.0f) < 0.01f);
    CHECK(fabsf(r.temperature_c - 25.0f) < 0.01f);
    CHECK(fabsf(r.humidity_pct - 50.0f) < 0.01f);

    raw[4] ^= 0x01; /* помеха на шине: байт температуры искажён */
    CHECK(alveola_scd4x_decode(raw, &r) == ALVEOLA_ERR_CRC);

    word(&raw[0], 0);
    word(&raw[3], 0x6666);
    CHECK(alveola_scd4x_decode(raw, &r) == ALVEOLA_ERR_NO_DATA);
}

static void test_data_ready(void)
{
    uint8_t raw[3];
    bool ready = true;
    word(raw, 0x8000); /* младшие 11 бит — нули: не готово */
    CHECK(alveola_scd4x_data_ready(raw, &ready) == ALVEOLA_OK && !ready);
    word(raw, 0x0006);
    CHECK(alveola_scd4x_data_ready(raw, &ready) == ALVEOLA_OK && ready);
    raw[2] ^= 0xFF;
    CHECK(alveola_scd4x_data_ready(raw, &ready) == ALVEOLA_ERR_CRC);
}

static void test_telemetry_json(void)
{
    char want[512], buf[256];
    golden("golden_telemetry.json", want, sizeof want);
    alveola_reading_t r = {.co2_ppm = 1250.04f, .temperature_c = 23.36f, .humidity_pct = 41.72f};
    int n = alveola_telemetry_json(buf, sizeof buf, &r, 1790845200000LL, "0.1.0", false);
    CHECK(n == (int)strlen(want));
    CHECK(strcmp(buf, want) == 0);

    /* Часы не синхронизированы: measured_at не передаётся. */
    n = alveola_telemetry_json(buf, sizeof buf, &r, -1, "0.1.0", true);
    CHECK(n > 0 && strstr(buf, "measured_at") == NULL && strstr(buf, "\"buffered\":true") != NULL);
    CHECK(buf[0] == '{' && buf[1] == '"' && buf[2] == 'c');

    /* Экранирование версии и нехватка буфера. */
    n = alveola_telemetry_json(buf, sizeof buf, &r, -1, "0.1\"x", false);
    CHECK(n > 0 && strstr(buf, "\"firmware_version\":\"0.1\\\"x\"") != NULL);
    char small[16];
    CHECK(alveola_telemetry_json(small, sizeof small, &r, -1, "0.1.0", false) == -1);
}

static void test_heartbeat_json(void)
{
    char want[512], buf[256];
    golden("golden_heartbeat.json", want, sizeof want);
    int n = alveola_heartbeat_json(buf, sizeof buf, 1790845200000LL, "0.1.0", 3600, -61);
    CHECK(n == (int)strlen(want));
    CHECK(strcmp(buf, want) == 0);

    n = alveola_heartbeat_json(buf, sizeof buf, -1, "", 5, 0);
    CHECK(n > 0 && strcmp(buf, "{\"uptime_sec\":5}") == 0);
}

/* 0x89 — временный отказ (EMQX завершает прежнюю регистрацию клиента, R2.3.1):
 * устройство подключается снова; 0x8A — запрет, 0x86 — неверные учётные
 * данные: отказ по существу. */
static void test_connack_temporary(void)
{
    CHECK(alveola_connack_temporary(0x89U));
    CHECK(!alveola_connack_temporary(0x8AU));
    CHECK(!alveola_connack_temporary(0x86U));
    CHECK(!alveola_connack_temporary(0x00U));
}

/* Тесты выпуска и ротации — enroll_test.c (R1.1.7); обновления по
 * воздуху — ota_test.c (R1.2.2). */
int enroll_tests(void);
int ota_tests(void);
/* Команды платформы — command_test.c (R1.2.3). */
int command_tests(void);
/* Буфер показаний — buffer_test.c (R1.2.4). */
int buffer_tests(void);

int main(void)
{
    test_crc();
    test_decode();
    test_data_ready();
    test_telemetry_json();
    test_heartbeat_json();
    test_connack_temporary();
    failures += enroll_tests();
    failures += ota_tests();
    failures += command_tests();
    failures += buffer_tests();
    if (failures > 0) {
        fprintf(stderr, "провалено проверок: %d\n", failures);
        return 1;
    }
    printf("alveola_core: все проверки пройдены\n");
    return 0;
}
