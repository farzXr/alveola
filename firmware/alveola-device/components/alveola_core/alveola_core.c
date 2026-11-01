/*
 * alveola_core — см. include/alveola_core.h.
 */
#include "alveola_core.h"

#include <math.h>
#include <stdarg.h>
#include <stdio.h>

uint8_t alveola_scd4x_crc(const uint8_t *data, size_t len)
{
    uint8_t crc = 0xFF;
    for (size_t i = 0; i < len; i++) {
        crc ^= data[i];
        for (int bit = 0; bit < 8; bit++) {
            crc = (crc & 0x80) ? (uint8_t)((crc << 1) ^ 0x31) : (uint8_t)(crc << 1);
        }
    }
    return crc;
}

/* word — слово по смещению off с проверкой CRC следующего байта. */
static alveola_err_t word_at(const uint8_t *raw, size_t off, uint16_t *out)
{
    if (alveola_scd4x_crc(&raw[off], 2) != raw[off + 2]) {
        return ALVEOLA_ERR_CRC;
    }
    *out = (uint16_t)((raw[off] << 8) | raw[off + 1]);
    return ALVEOLA_OK;
}

alveola_err_t alveola_scd4x_decode(const uint8_t raw[SCD4X_MEASUREMENT_LEN], alveola_reading_t *out)
{
    uint16_t co2, t, rh;
    alveola_err_t err;
    if ((err = word_at(raw, 0, &co2)) != ALVEOLA_OK ||
        (err = word_at(raw, 3, &t)) != ALVEOLA_OK ||
        (err = word_at(raw, 6, &rh)) != ALVEOLA_OK) {
        return err;
    }
    if (co2 == 0) {
        return ALVEOLA_ERR_NO_DATA;
    }
    /* Пересчёт — datasheet SCD4x, раздел 3.5.2. */
    out->co2_ppm = (float)co2;
    out->temperature_c = -45.0f + 175.0f * (float)t / 65535.0f;
    out->humidity_pct = 100.0f * (float)rh / 65535.0f;
    return ALVEOLA_OK;
}

alveola_err_t alveola_scd4x_data_ready(const uint8_t raw[3], bool *ready)
{
    uint16_t status;
    alveola_err_t err = word_at(raw, 0, &status);
    if (err != ALVEOLA_OK) {
        return err;
    }
    *ready = (status & 0x07FF) != 0;
    return ALVEOLA_OK;
}

/* round1 — значение с одним знаком после запятой: точность датчика
 * (±0,8 °C, ±6 % RH) больше не даёт, а короткое тело экономит трафик. */
static double round1(float v)
{
    return round((double)v * 10.0) / 10.0;
}

/* appendf дописывает форматированный фрагмент; false — буфер мал. */
static bool appendf(char *buf, size_t size, size_t *pos, const char *fmt, ...)
    __attribute__((format(printf, 4, 5)));

static bool appendf(char *buf, size_t size, size_t *pos, const char *fmt, ...)
{
    if (*pos >= size) {
        return false;
    }
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(buf + *pos, size - *pos, fmt, ap);
    va_end(ap);
    if (n < 0 || (size_t)n >= size - *pos) {
        return false;
    }
    *pos += (size_t)n;
    return true;
}

/* json_string дописывает строку JSON; версия прошивки — из Kconfig, но
 * кавычки и обратную косую черту всё равно экранируем. */
static bool json_string(char *buf, size_t size, size_t *pos, const char *s)
{
    if (!appendf(buf, size, pos, "\"")) {
        return false;
    }
    for (; *s; s++) {
        unsigned char c = (unsigned char)*s;
        bool ok;
        if (c == '"' || c == '\\') {
            ok = appendf(buf, size, pos, "\\%c", c);
        } else if (c < 0x20) {
            ok = appendf(buf, size, pos, "\\u%04x", c);
        } else {
            ok = appendf(buf, size, pos, "%c", c);
        }
        if (!ok) {
            return false;
        }
    }
    return appendf(buf, size, pos, "\"");
}

int alveola_telemetry_json(char *buf, size_t size, const alveola_reading_t *r,
                           int64_t measured_at_ms, const char *firmware_version, bool buffered)
{
    size_t pos = 0;
    bool ok = appendf(buf, size, &pos, "{");
    if (ok && measured_at_ms >= 0) {
        ok = appendf(buf, size, &pos, "\"measured_at\":%lld,", (long long)measured_at_ms);
    }
    ok = ok && appendf(buf, size, &pos, "\"co2_ppm\":%.1f,\"temperature_c\":%.1f,\"humidity_pct\":%.1f",
                       round1(r->co2_ppm), round1(r->temperature_c), round1(r->humidity_pct));
    if (ok && firmware_version != NULL && firmware_version[0] != '\0') {
        ok = appendf(buf, size, &pos, ",\"firmware_version\":") &&
             json_string(buf, size, &pos, firmware_version);
    }
    ok = ok && appendf(buf, size, &pos, ",\"buffered\":%s}", buffered ? "true" : "false");
    return ok ? (int)pos : -1;
}

int alveola_heartbeat_json(char *buf, size_t size, int64_t sent_at_ms, const char *firmware_version,
                           int64_t uptime_sec, int rssi_dbm)
{
    size_t pos = 0;
    bool ok = appendf(buf, size, &pos, "{");
    const char *sep = "";
    if (ok && sent_at_ms >= 0) {
        ok = appendf(buf, size, &pos, "\"sent_at\":%lld", (long long)sent_at_ms);
        sep = ",";
    }
    if (ok && firmware_version != NULL && firmware_version[0] != '\0') {
        ok = appendf(buf, size, &pos, "%s\"firmware_version\":", sep) &&
             json_string(buf, size, &pos, firmware_version);
        sep = ",";
    }
    ok = ok && appendf(buf, size, &pos, "%s\"uptime_sec\":%lld", sep, (long long)uptime_sec);
    if (ok && rssi_dbm != 0) {
        ok = appendf(buf, size, &pos, ",\"rssi_dbm\":%d", rssi_dbm);
    }
    ok = ok && appendf(buf, size, &pos, "}");
    return ok ? (int)pos : -1;
}

bool alveola_connack_temporary(unsigned reason_code)
{
    return reason_code == 0x89U;
}
