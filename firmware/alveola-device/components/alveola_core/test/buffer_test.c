/*
 * Тесты буфера показаний (R1.2.4): make -C test. US-404: час без связи
 * при интервале 30 с — 120 показаний; FR-18b — не меньше 2 часов (240).
 */
#include <stdio.h>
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

static alveola_buffer_t buf;

static void test_hour_outage(void)
{
    alveola_buffer_init(&buf);
    alveola_buffered_t got;
    CHECK(!alveola_buffer_peek(&buf, &got));
    /* Час без связи при интервале 30 с — 120 показаний, порядок сохранён. */
    for (int i = 0; i < 120; i++) {
        alveola_reading_t r = {.co2_ppm = (float)(600 + i), .temperature_c = 22.0f, .humidity_pct = 45.0f};
        alveola_buffer_push(&buf, &r, 1790845200000LL + (int64_t)i * 30000);
    }
    CHECK(alveola_buffer_count(&buf) == 120 && buf.dropped == 0);
    for (int i = 0; i < 120; i++) {
        CHECK(alveola_buffer_peek(&buf, &got));
        CHECK(got.measured_at_ms == 1790845200000LL + (int64_t)i * 30000 && got.reading.co2_ppm == (float)(600 + i));
        alveola_buffer_pop(&buf);
    }
    CHECK(alveola_buffer_count(&buf) == 0);
    alveola_buffer_pop(&buf); /* пустой — без эффекта */
    CHECK(alveola_buffer_count(&buf) == 0);
}

static void test_overflow_keeps_newest(void)
{
    alveola_buffer_init(&buf);
    CHECK(ALVEOLA_BUFFER_CAPACITY * 30 >= 2 * 3600); /* FR-18b: 2 ч при 30 с */
    for (int i = 0; i < ALVEOLA_BUFFER_CAPACITY + 10; i++) {
        alveola_reading_t r = {.co2_ppm = (float)i};
        alveola_buffer_push(&buf, &r, i);
    }
    alveola_buffered_t got;
    CHECK(alveola_buffer_count(&buf) == ALVEOLA_BUFFER_CAPACITY && buf.dropped == 10);
    CHECK(alveola_buffer_peek(&buf, &got) && got.measured_at_ms == 10); /* вытеснены самые старые */
}

/* Отметка «из буфера» в теле публикации (06, раздел 3.1). */
static void test_buffered_json(void)
{
    char body[192];
    alveola_reading_t r = {.co2_ppm = 640.5f, .temperature_c = 22.4f, .humidity_pct = 45.1f};
    int n = alveola_telemetry_json(body, sizeof body, &r, 1790845200000LL, "0.3.0", true);
    CHECK(n > 0 && strstr(body, "\"buffered\":true") != NULL && strstr(body, "\"measured_at\":1790845200000") != NULL);
}

int buffer_tests(void)
{
    test_hour_outage();
    test_overflow_keeps_newest();
    test_buffered_json();
    return failures;
}
