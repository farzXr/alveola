/*
 * Тесты обмена с точкой входа устройств и расписания ротации (R1.1.7):
 * make -C test. Эталон ответа golden_bootstrap_response.json —
 * DeviceBootstrapResponse контракта; тот же файл разбирает тест точки
 * входа на Go (internal/device/provisioning/adapter/httpin) схемой
 * контракта, так что поля прошивки и сервера сверяются одним эталоном.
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

static void test_rotation_due(void)
{
    const int64_t now = 1790000000;
    CHECK(!alveola_rotation_due(now + ALVEOLA_ROTATION_WINDOW_SEC + 1, now));
    CHECK(alveola_rotation_due(now + ALVEOLA_ROTATION_WINDOW_SEC, now));
    CHECK(alveola_rotation_due(now + 3600, now));
    CHECK(alveola_rotation_due(now - 3600, now)); /* истёк — тоже «пора»: точка входа ответит 401 */
}

static void test_rfc3339(void)
{
    int64_t t = 0;
    CHECK(alveola_parse_rfc3339("1970-01-01T00:00:00Z", &t) == ALVEOLA_OK && t == 0);
    CHECK(alveola_parse_rfc3339("2026-10-04T12:00:00Z", &t) == ALVEOLA_OK && t == 1791115200);
    CHECK(alveola_parse_rfc3339("2026-10-04T15:00:00+03:00", &t) == ALVEOLA_OK && t == 1791115200);
    CHECK(alveola_parse_rfc3339("2026-10-04T12:00:00.987654321Z", &t) == ALVEOLA_OK && t == 1791115200);
    CHECK(alveola_parse_rfc3339("2028-02-29T00:00:00Z", &t) == ALVEOLA_OK && t == 1835395200);
    CHECK(alveola_parse_rfc3339("2026-10-04 12:00:00Z", &t) == ALVEOLA_ERR_FORMAT);
    CHECK(alveola_parse_rfc3339("2026-13-04T12:00:00Z", &t) == ALVEOLA_ERR_FORMAT);
    CHECK(alveola_parse_rfc3339("2026-10-04T12:00:00", &t) == ALVEOLA_ERR_FORMAT);
    CHECK(alveola_parse_rfc3339("2026-10-04T12:00:00Zjunk", &t) == ALVEOLA_ERR_FORMAT);
}

static void test_csr_body(void)
{
    char buf[128];
    /* base64("ab") = "YWI=", base64("abc") = "YWJj" (RFC 4648, раздел 10). */
    CHECK(alveola_csr_body_json(buf, sizeof buf, "ab") > 0 && strcmp(buf, "{\"csr\":\"YWI=\"}") == 0);
    CHECK(alveola_csr_body_json(buf, sizeof buf, "abc") > 0 && strcmp(buf, "{\"csr\":\"YWJj\"}") == 0);
    CHECK(alveola_csr_body_json(buf, sizeof buf, "a") > 0 && strcmp(buf, "{\"csr\":\"YQ==\"}") == 0);
    CHECK(alveola_csr_body_json(buf, 12, "abcdef") == -1);
}

static void test_json_string(void)
{
    char out[64];
    const char *json = "{\"a\":1,\"nested\":{\"deviceId\":\"inner\"},\"deviceId\" : \"d\\/1\\n\\u0041\",\"x\":[\"deviceId\"]}";
    CHECK(alveola_json_string(json, "deviceId", out, sizeof out) == 5 && strcmp(out, "d/1\nA") == 0);
    CHECK(alveola_json_string(json, "a", out, sizeof out) == -1);       /* не строка */
    CHECK(alveola_json_string(json, "missing", out, sizeof out) == -1);
    CHECK(alveola_json_string(json, "deviceId", out, 3) == -2);         /* буфер мал */
    CHECK(alveola_json_string("{\"k\":\"\\q\"}", "k", out, sizeof out) == -2);
    CHECK(alveola_json_string("{\"k\":\"\\u00e9\"}", "k", out, sizeof out) == -2);
    CHECK(alveola_json_string("[\"k\"]", "k", out, sizeof out) == -1);
}

static void test_uuid4(void)
{
    uint8_t rnd[16];
    memset(rnd, 0xFF, sizeof rnd);
    char out[37];
    alveola_uuid4(rnd, out);
    CHECK(strcmp(out, "ffffffff-ffff-4fff-bfff-ffffffffffff") == 0);
    memset(rnd, 0, sizeof rnd);
    alveola_uuid4(rnd, out);
    CHECK(strcmp(out, "00000000-0000-4000-8000-000000000000") == 0);
}

static char *read_golden(const char *name)
{
    char path[512];
    snprintf(path, sizeof path, "%s/%s", GOLDEN_DIR, name);
    FILE *f = fopen(path, "r");
    if (f == NULL) {
        fprintf(stderr, "нет эталона %s\n", path);
        exit(2);
    }
    static char buf[16384];
    size_t n = fread(buf, 1, sizeof buf - 1, f);
    fclose(f);
    buf[n] = '\0';
    return buf;
}

static void test_parse_enrollment(void)
{
    static alveola_enrollment_t e;
    const char *json = read_golden("golden_bootstrap_response.json");
    CHECK(alveola_parse_enrollment(json, &e) == ALVEOLA_OK);
    CHECK(strcmp(e.device_id, "0192f0c4-7b1e-7c3a-9d2e-5f6a7b8c9d0e") == 0);
    CHECK(strcmp(e.mqtt_endpoint, "mqtts://mqtt.alveola.ru:8883") == 0);
    CHECK(strncmp(e.certificate_pem, "-----BEGIN CERTIFICATE-----\n", 28) == 0);
    CHECK(strstr(e.certificate_pem, "-----END CERTIFICATE-----\n") != NULL);
    CHECK(e.expires_at == 1798884245); /* 2027-01-02T10:04:05Z */
    CHECK(alveola_parse_enrollment("{\"deviceId\":\"x\"}", &e) == ALVEOLA_ERR_FORMAT);
    CHECK(alveola_parse_enrollment("{\"deviceId\":\"x\",\"operationalCertificate\":\"not pem\","
                                   "\"mqttEndpoint\":\"m\",\"expiresAt\":\"2027-01-02T10:04:05Z\"}",
                                   &e) == ALVEOLA_ERR_FORMAT);
}

int enroll_tests(void)
{
    test_rotation_due();
    test_rfc3339();
    test_csr_body();
    test_json_string();
    test_uuid4();
    test_parse_enrollment();
    return failures;
}
