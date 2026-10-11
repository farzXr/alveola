/*
 * alveola_core: выпуск и ротация операционного сертификата (R1.1.7) — см.
 * include/alveola_core.h.
 */
#include <stdio.h>
#include <string.h>

#include "alveola_core.h"

bool alveola_rotation_due(int64_t expires_at, int64_t now)
{
    return expires_at - now <= ALVEOLA_ROTATION_WINDOW_SEC;
}

/* digits читает n десятичных цифр. */
static bool digits(const char **p, int n, int *out)
{
    int v = 0;
    for (int i = 0; i < n; i++) {
        char c = (*p)[i];
        if (c < '0' || c > '9') {
            return false;
        }
        v = v * 10 + (c - '0');
    }
    *p += n;
    *out = v;
    return true;
}

/* days_from_civil — дни от 1970-01-01 (алгоритм Г. Хиннанта). */
static int64_t days_from_civil(int y, int m, int d)
{
    y -= m <= 2;
    const int64_t era = (y >= 0 ? y : y - 399) / 400;
    const int64_t yoe = y - era * 400;
    const int64_t doy = (153 * (m + (m > 2 ? -3 : 9)) + 2) / 5 + d - 1;
    const int64_t doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    return era * 146097 + doe - 719468;
}

static bool expect(const char **p, char c)
{
    if (**p != c) {
        return false;
    }
    (*p)++;
    return true;
}

alveola_err_t alveola_parse_rfc3339(const char *s, int64_t *unix_sec)
{
    const char *p = s;
    int y, mo, d, h, mi, sec;
    if (!digits(&p, 4, &y) || !expect(&p, '-') || !digits(&p, 2, &mo) || !expect(&p, '-') ||
        !digits(&p, 2, &d) || (*p != 'T' && *p != 't') || !(p++, digits(&p, 2, &h)) ||
        !expect(&p, ':') || !digits(&p, 2, &mi) || !expect(&p, ':') || !digits(&p, 2, &sec)) {
        return ALVEOLA_ERR_FORMAT;
    }
    if (mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || sec > 60) {
        return ALVEOLA_ERR_FORMAT;
    }
    if (*p == '.') {
        p++;
        if (*p < '0' || *p > '9') {
            return ALVEOLA_ERR_FORMAT;
        }
        while (*p >= '0' && *p <= '9') {
            p++; /* доли секунды срок сертификата не меняют */
        }
    }
    int64_t offset = 0;
    if (*p == 'Z' || *p == 'z') {
        p++;
    } else if (*p == '+' || *p == '-') {
        int sign = *p == '-' ? -1 : 1;
        int oh, om;
        p++;
        if (!digits(&p, 2, &oh) || !expect(&p, ':') || !digits(&p, 2, &om) || oh > 23 || om > 59) {
            return ALVEOLA_ERR_FORMAT;
        }
        offset = sign * (int64_t)(oh * 3600 + om * 60);
    } else {
        return ALVEOLA_ERR_FORMAT;
    }
    if (*p != '\0') {
        return ALVEOLA_ERR_FORMAT;
    }
    *unix_sec = days_from_civil(y, mo, d) * 86400 + h * 3600 + mi * 60 + sec - offset;
    return ALVEOLA_OK;
}

static const char b64[] = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

int alveola_csr_body_json(char *buf, size_t size, const char *csr_pem)
{
    static const char head[] = "{\"csr\":\"";
    static const char tail[] = "\"}";
    size_t n = strlen(csr_pem);
    size_t need = sizeof head - 1 + 4 * ((n + 2) / 3) + sizeof tail - 1 + 1;
    if (need > size) {
        return -1;
    }
    size_t pos = 0;
    memcpy(buf, head, sizeof head - 1);
    pos += sizeof head - 1;
    const unsigned char *in = (const unsigned char *)csr_pem;
    for (size_t i = 0; i < n; i += 3) {
        uint32_t v = (uint32_t)in[i] << 16;
        if (i + 1 < n) {
            v |= (uint32_t)in[i + 1] << 8;
        }
        if (i + 2 < n) {
            v |= in[i + 2];
        }
        buf[pos++] = b64[(v >> 18) & 0x3F];
        buf[pos++] = b64[(v >> 12) & 0x3F];
        buf[pos++] = i + 1 < n ? b64[(v >> 6) & 0x3F] : '=';
        buf[pos++] = i + 2 < n ? b64[v & 0x3F] : '=';
    }
    memcpy(buf + pos, tail, sizeof tail - 1);
    pos += sizeof tail - 1;
    buf[pos] = '\0';
    return (int)pos;
}

/* skip_ws пропускает пробельные символы JSON. */
static const char *skip_ws(const char *p)
{
    while (*p == ' ' || *p == '\t' || *p == '\n' || *p == '\r') {
        p++;
    }
    return p;
}

/* string_end — конец строки JSON, начинающейся после открывающей кавычки
 * (указатель на закрывающую кавычку); NULL — строка не закрыта. */
static const char *string_end(const char *p)
{
    for (; *p != '\0'; p++) {
        if (*p == '\\') {
            if (p[1] == '\0') {
                return NULL;
            }
            p++;
        } else if (*p == '"') {
            return p;
        }
    }
    return NULL;
}

static int hexval(char c)
{
    if (c >= '0' && c <= '9') {
        return c - '0';
    }
    if (c >= 'a' && c <= 'f') {
        return c - 'a' + 10;
    }
    if (c >= 'A' && c <= 'F') {
        return c - 'A' + 10;
    }
    return -1;
}

/* unescape копирует строку JSON [p, end) в out с разбором экранирования. */
static int unescape(const char *p, const char *end, char *out, size_t size)
{
    size_t n = 0;
    while (p < end) {
        char c = *p++;
        if (c == '\\') {
            char e = *p++;
            switch (e) {
            case 'n': c = '\n'; break;
            case 'r': c = '\r'; break;
            case 't': c = '\t'; break;
            case 'b': c = '\b'; break;
            case 'f': c = '\f'; break;
            case '"': case '\\': case '/': c = e; break;
            case 'u': {
                int v = 0;
                for (int i = 0; i < 4; i++) {
                    int h = p < end ? hexval(*p++) : -1;
                    if (h < 0) {
                        return -2;
                    }
                    v = v * 16 + h;
                }
                if (v > 0x7F) {
                    return -2; /* не ASCII: в ответе точки входа таких нет */
                }
                c = (char)v;
                break;
            }
            default:
                return -2;
            }
        }
        if (n + 1 >= size) {
            return -2;
        }
        out[n++] = c;
    }
    out[n] = '\0';
    return (int)n;
}

int alveola_json_string(const char *json, const char *key, char *out, size_t size)
{
    const char *p = skip_ws(json);
    if (*p != '{') {
        return -1;
    }
    p++;
    size_t klen = strlen(key);
    int depth = 0;
    while (*p != '\0') {
        p = skip_ws(p);
        if (*p == '"') {
            const char *s = p + 1;
            const char *e = string_end(s);
            if (e == NULL) {
                return -1;
            }
            p = skip_ws(e + 1);
            bool is_key = *p == ':';
            if (is_key && depth == 0 && (size_t)(e - s) == klen && strncmp(s, key, klen) == 0) {
                p = skip_ws(p + 1);
                if (*p != '"') {
                    return -1;
                }
                const char *vs = p + 1;
                const char *ve = string_end(vs);
                if (ve == NULL) {
                    return -1;
                }
                return unescape(vs, ve, out, size);
            }
            if (is_key) {
                p++;
            }
            continue;
        }
        if (*p == '{' || *p == '[') {
            depth++;
        } else if (*p == '}' || *p == ']') {
            if (depth == 0) {
                return -1;
            }
            depth--;
        }
        p++;
    }
    return -1;
}

void alveola_uuid4(const uint8_t rnd[16], char out[37])
{
    uint8_t b[16];
    memcpy(b, rnd, sizeof b);
    b[6] = (uint8_t)((b[6] & 0x0F) | 0x40); /* версия 4 */
    b[8] = (uint8_t)((b[8] & 0x3F) | 0x80); /* вариант RFC 4122 */
    snprintf(out, 37, "%02x%02x%02x%02x-%02x%02x-%02x%02x-%02x%02x-%02x%02x%02x%02x%02x%02x",
             b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7], b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15]);
}

/* field читает обязательное строковое поле. */
static alveola_err_t field(const char *json, const char *key, char *out, size_t size)
{
    int n = alveola_json_string(json, key, out, size);
    if (n == -2) {
        return ALVEOLA_ERR_BUFFER;
    }
    if (n <= 0) {
        return ALVEOLA_ERR_FORMAT;
    }
    return ALVEOLA_OK;
}

alveola_err_t alveola_parse_enrollment(const char *json, alveola_enrollment_t *out)
{
    char expires[48];
    alveola_err_t err;
    if ((err = field(json, "deviceId", out->device_id, sizeof out->device_id)) != ALVEOLA_OK ||
        (err = field(json, "operationalCertificate", out->certificate_pem, sizeof out->certificate_pem)) != ALVEOLA_OK ||
        (err = field(json, "mqttEndpoint", out->mqtt_endpoint, sizeof out->mqtt_endpoint)) != ALVEOLA_OK ||
        (err = field(json, "expiresAt", expires, sizeof expires)) != ALVEOLA_OK) {
        return err;
    }
    if (strstr(out->certificate_pem, "-----BEGIN CERTIFICATE-----") == NULL) {
        return ALVEOLA_ERR_FORMAT;
    }
    return alveola_parse_rfc3339(expires, &out->expires_at);
}
