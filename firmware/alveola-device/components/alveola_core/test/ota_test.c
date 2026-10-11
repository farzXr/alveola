/*
 * Тесты решений обновления по воздуху (R1.2.2): make -C test. Эталоны
 * golden_firmware_update.json (ответ checkFirmwareUpdate) и
 * golden_firmware_report.json (тело reportFirmwareUpdate) разбирает и
 * тест точки входа на Go схемами контракта
 * (internal/device/provisioning/adapter/httpin/golden_test.go).
 */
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

/* read_file читает эталон без завершающего перевода строки (редактор и
 * блок кода документа его добавляют, тело публикации — нет). */
static char *read_file(const char *name)
{
    char path[512];
    snprintf(path, sizeof path, "%s/%s", GOLDEN_DIR, name);
    FILE *f = fopen(path, "r");
    if (f == NULL) {
        fprintf(stderr, "нет эталона %s\n", path);
        exit(2);
    }
    static char buf[4096];
    size_t n = fread(buf, 1, sizeof buf - 1, f);
    fclose(f);
    while (n > 0 && (buf[n - 1] == '\n' || buf[n - 1] == '\r')) {
        n--;
    }
    buf[n] = '\0';
    return buf;
}

static void test_version(void)
{
    alveola_version_t a, b;
    CHECK(alveola_version_parse("0.3.0", &a) == ALVEOLA_OK && a.major == 0 && a.minor == 3 && a.patch == 0);
    CHECK(alveola_version_parse("1.12.105", &b) == ALVEOLA_OK && b.minor == 12 && b.patch == 105);
    CHECK(alveola_version_cmp(&a, &b) == -1 && alveola_version_cmp(&b, &a) == 1 && alveola_version_cmp(&a, &a) == 0);
    alveola_version_t nine, ten;
    CHECK(alveola_version_parse("0.9.0", &nine) == ALVEOLA_OK && alveola_version_parse("0.10.0", &ten) == ALVEOLA_OK);
    CHECK(alveola_version_cmp(&nine, &ten) == -1); /* число, а не строка */
    const char *bad[] = {"", "1", "0.3", "0.3.0.1", "v0.3.0", "0.03.0", "0.3.0-rc1", "1..0", "1234567.0.0"};
    for (size_t i = 0; i < sizeof bad / sizeof bad[0]; i++) {
        CHECK(alveola_version_parse(bad[i], &a) == ALVEOLA_ERR_FORMAT);
    }
}

static void test_json_int(void)
{
    int64_t v = 0;
    CHECK(alveola_json_int("{\"a\":\"x\",\"n\": 42}", "n", &v) == ALVEOLA_OK && v == 42);
    CHECK(alveola_json_int("{\"n\":-7}", "n", &v) == ALVEOLA_OK && v == -7);
    CHECK(alveola_json_int("{\"o\":{\"n\":1},\"n\":2}", "n", &v) == ALVEOLA_OK && v == 2); /* вложенное — мимо */
    CHECK(alveola_json_int("{\"n\":\"42\"}", "n", &v) == ALVEOLA_ERR_FORMAT);
    CHECK(alveola_json_int("{\"n\":1.5}", "n", &v) == ALVEOLA_ERR_FORMAT);
    CHECK(alveola_json_int("{\"m\":1}", "n", &v) == ALVEOLA_ERR_FORMAT);
}

static void test_parse_offer(void)
{
    alveola_offer_t o;
    CHECK(alveola_parse_offer(read_file("golden_firmware_update.json"), &o) == ALVEOLA_OK);
    CHECK(strcmp(o.release_id, "0192f0c4-7b1e-7c3a-9d2e-5f6a7b8c9d0f") == 0);
    CHECK(strcmp(o.version, "0.3.0") == 0 && o.secure_version == 1 && o.size_bytes == 991232);
    CHECK(strcmp(o.image_path, "/api/v1/devices/firmware/0192f0c4-7b1e-7c3a-9d2e-5f6a7b8c9d0f/image") == 0);
    /* Адрес на другом хосте и неверная контрольная сумма — отказ. */
    CHECK(alveola_parse_offer("{\"releaseId\":\"r\",\"version\":\"0.3.0\",\"secureVersion\":1,\"sizeBytes\":1,"
                              "\"sha256\":\"6b86b273ff34fce19d6b804eff5a3f5747ada4eaa22f1d49c01e52ddb7875b4b\","
                              "\"imagePath\":\"https://evil.example/x.bin\"}",
                              &o) == ALVEOLA_ERR_FORMAT);
    CHECK(alveola_parse_offer("{\"releaseId\":\"r\",\"version\":\"0.3.0\",\"secureVersion\":1,\"sizeBytes\":1,"
                              "\"sha256\":\"XYZ\",\"imagePath\":\"/api/v1/devices/firmware/r/image\"}",
                              &o) == ALVEOLA_ERR_FORMAT);
    CHECK(alveola_parse_offer("{\"releaseId\":\"r\"}", &o) == ALVEOLA_ERR_FORMAT);
}

static void test_check_offer(void)
{
    alveola_offer_t o = {.version = "0.3.0", .secure_version = 1, .size_bytes = 1000};
    CHECK(alveola_ota_check_offer("0.2.0", &o, 1, 3145728) == ALVEOLA_OTA_ACCEPT);
    CHECK(alveola_ota_check_offer("0.3.0", &o, 1, 3145728) == ALVEOLA_OTA_NOT_NEWER);
    CHECK(alveola_ota_check_offer("0.4.0", &o, 1, 3145728) == ALVEOLA_OTA_NOT_NEWER);
    CHECK(alveola_ota_check_offer("0.2.0", &o, 2, 3145728) == ALVEOLA_OTA_SECURE_VERSION);
    CHECK(alveola_ota_check_offer("0.2.0", &o, 1, 999) == ALVEOLA_OTA_TOO_LARGE);
    CHECK(alveola_ota_check_offer("1", &o, 0, 3145728) == ALVEOLA_OTA_ACCEPT); /* сборка без PROJECT_VER */
    CHECK(alveola_ota_check_image(&o, "0.3.0", 1, 1) == ALVEOLA_OTA_ACCEPT);
    CHECK(alveola_ota_check_image(&o, "0.3.1", 1, 1) == ALVEOLA_OTA_MISMATCH);
    CHECK(alveola_ota_check_image(&o, "0.3.0", 2, 1) == ALVEOLA_OTA_MISMATCH);
    alveola_offer_t low = {.version = "0.3.0", .secure_version = 0};
    CHECK(alveola_ota_check_image(&low, "0.3.0", 0, 1) == ALVEOLA_OTA_SECURE_VERSION);
    CHECK(strcmp(alveola_ota_verdict_name(ALVEOLA_OTA_NOT_NEWER), "NOT_NEWER") == 0);
}

static void test_report_json(void)
{
    char buf[512];
    const char *want = read_file("golden_firmware_report.json");
    int n = alveola_firmware_report_json(buf, sizeof buf, "0192f0c4-7b1e-7c3a-9d2e-5f6a7b8c9d0f", "rolledBack",
                                         "ESP_OTA_IMG_ABORTED");
    CHECK(n == (int)strlen(want) && strcmp(buf, want) == 0);
    n = alveola_firmware_report_json(buf, sizeof buf, "r", "succeeded", NULL);
    CHECK(n > 0 && strcmp(buf, "{\"releaseId\":\"r\",\"outcome\":\"succeeded\"}") == 0);
    char reason[300];
    memset(reason, 'x', sizeof reason - 1);
    reason[sizeof reason - 1] = '\0';
    n = alveola_firmware_report_json(buf, sizeof buf, "r", "failed", reason);
    CHECK(n > 0 && strlen(strstr(buf, "\"reason\":\"") + 10) == 200 + 2); /* 200 символов, кавычка и скобка */
    n = alveola_firmware_report_json(buf, sizeof buf, "r", "failed", "a\"b");
    CHECK(n > 0 && strstr(buf, "\"reason\":\"a\\\"b\"") != NULL);
    char small[16];
    CHECK(alveola_firmware_report_json(small, sizeof small, "r", "succeeded", NULL) == -1);
}

static void test_boot(void)
{
    CHECK(alveola_ota_boot(false, NULL, "0.2.0") == ALVEOLA_BOOT_NORMAL);
    CHECK(alveola_ota_boot(true, "", "0.3.0") == ALVEOLA_BOOT_CONFIRM);
    CHECK(alveola_ota_boot(true, "0.3.0", "0.3.0") == ALVEOLA_BOOT_CONFIRM);
    /* Подтверждённый образ без записи (питание пропало после подтверждения,
     * до отчёта) — отчёт всё равно уйдёт: версия совпадает. */
    CHECK(alveola_ota_boot(false, "0.3.0", "0.3.0") == ALVEOLA_BOOT_CONFIRM);
    CHECK(alveola_ota_boot(false, "0.3.0", "0.2.0") == ALVEOLA_BOOT_ROLLED_BACK);
}

int ota_tests(void)
{
    test_version();
    test_json_int();
    test_parse_offer();
    test_check_offer();
    test_report_json();
    test_boot();
    return failures;
}
