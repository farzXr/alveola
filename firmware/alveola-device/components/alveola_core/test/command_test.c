/*
 * Тесты команд платформы (R1.2.3): make -C test. Эталоны
 * golden_command.json (порождает Device Runtime) и golden_command_ack.json
 * (разбирает Device Runtime) сверяются и тестами Go
 * (internal/device/runtime/domain/command_test.go).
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
    static char buf[1024];
    size_t n = fread(buf, 1, sizeof buf - 1, f);
    fclose(f);
    while (n > 0 && (buf[n - 1] == '\n' || buf[n - 1] == '\r')) {
        n--;
    }
    buf[n] = '\0';
    return buf;
}

static void test_command_roundtrip(void)
{
    alveola_command_t c;
    CHECK(alveola_parse_command(read_file("golden_command.json"), &c) == ALVEOLA_OK);
    CHECK(strcmp(c.command_id, "0192f0c4-7b1e-7c3a-9d2e-5f6a7b8c9d10") == 0);
    CHECK(strcmp(c.kind, "SET_TELEMETRY_INTERVAL") == 0);
    CHECK(c.telemetry_interval_sec == 60 && c.expires_at == 1790931600000LL);

    int interval = 0;
    CHECK(alveola_command_decide(&c, 1790931000000LL, &interval) == NULL && interval == 60);
    CHECK(alveola_command_decide(&c, -1, &interval) == NULL); /* часы не синхронизированы */
    CHECK(strcmp(alveola_command_decide(&c, 1790931600001LL, &interval), "EXPIRED") == 0);

    char buf[256];
    const char *want = read_file("golden_command_ack.json");
    char wantcopy[256];
    strcpy(wantcopy, want);
    int n = alveola_command_ack_json(buf, sizeof buf, c.command_id, NULL, 60);
    CHECK(n == (int)strlen(wantcopy) && strcmp(buf, wantcopy) == 0);
}

static void test_command_rejects(void)
{
    alveola_command_t c;
    int interval = 0;
    CHECK(alveola_parse_command("{\"command_id\":\"x\",\"kind\":\"REBOOT\"}", &c) == ALVEOLA_OK);
    CHECK(strcmp(alveola_command_decide(&c, -1, &interval), "UNSUPPORTED_KIND") == 0);
    CHECK(alveola_parse_command("{\"command_id\":\"x\",\"kind\":\"SET_TELEMETRY_INTERVAL\",\"telemetry_interval_sec\":5}", &c) ==
          ALVEOLA_OK);
    CHECK(strcmp(alveola_command_decide(&c, -1, &interval), "INTERVAL_RANGE") == 0);
    CHECK(alveola_parse_command("{\"kind\":\"SET_TELEMETRY_INTERVAL\"}", &c) == ALVEOLA_ERR_FORMAT);
    char buf[128];
    CHECK(alveola_command_ack_json(buf, sizeof buf, "x", "INTERVAL_RANGE", 0) > 0 &&
          strcmp(buf, "{\"command_id\":\"x\",\"status\":\"FAILED\",\"error\":\"INTERVAL_RANGE\"}") == 0);
    CHECK(alveola_command_ack_json(buf, sizeof buf, "x\"", NULL, 60) == -1);
    char small[8];
    CHECK(alveola_command_ack_json(small, sizeof small, "x", NULL, 60) == -1);
}

int command_tests(void)
{
    test_command_roundtrip();
    test_command_rejects();
    return failures;
}
