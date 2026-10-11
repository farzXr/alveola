/*
 * alveola_core: решения обновления прошивки по воздуху (R1.2.2) — см.
 * include/alveola_core.h.
 */
#include <stdio.h>
#include <string.h>

#include "alveola_core.h"

alveola_err_t alveola_version_parse(const char *s, alveola_version_t *out)
{
    int part[3] = {0, 0, 0};
    const char *p = s;
    for (int i = 0; i < 3; i++) {
        const char *start = p;
        int v = 0;
        while (*p >= '0' && *p <= '9') {
            if (p - start >= 6) {
                return ALVEOLA_ERR_FORMAT;
            }
            v = v * 10 + (*p - '0');
            p++;
        }
        size_t len = (size_t)(p - start);
        if (len == 0 || (len > 1 && *start == '0')) {
            return ALVEOLA_ERR_FORMAT;
        }
        part[i] = v;
        if (i < 2) {
            if (*p != '.') {
                return ALVEOLA_ERR_FORMAT;
            }
            p++;
        }
    }
    if (*p != '\0') {
        return ALVEOLA_ERR_FORMAT;
    }
    out->major = part[0];
    out->minor = part[1];
    out->patch = part[2];
    return ALVEOLA_OK;
}

int alveola_version_cmp(const alveola_version_t *a, const alveola_version_t *b)
{
    const int d[3] = {a->major - b->major, a->minor - b->minor, a->patch - b->patch};
    for (int i = 0; i < 3; i++) {
        if (d[i] != 0) {
            return d[i] < 0 ? -1 : 1;
        }
    }
    return 0;
}

static const char *skip_ws(const char *p)
{
    while (*p == ' ' || *p == '\t' || *p == '\n' || *p == '\r') {
        p++;
    }
    return p;
}

/* skip_string — за закрывающую кавычку строки, начинающейся после
 * открывающей; NULL — строка не закрыта. */
static const char *skip_string(const char *p)
{
    for (; *p != '\0'; p++) {
        if (*p == '\\') {
            if (p[1] == '\0') {
                return NULL;
            }
            p++;
        } else if (*p == '"') {
            return p + 1;
        }
    }
    return NULL;
}

alveola_err_t alveola_json_int(const char *json, const char *key, int64_t *out)
{
    const char *p = skip_ws(json);
    if (*p != '{') {
        return ALVEOLA_ERR_FORMAT;
    }
    p++;
    size_t klen = strlen(key);
    int depth = 0;
    while (*p != '\0') {
        p = skip_ws(p);
        if (*p == '"') {
            const char *s = p + 1;
            const char *e = skip_string(s);
            if (e == NULL) {
                return ALVEOLA_ERR_FORMAT;
            }
            p = skip_ws(e);
            if (*p == ':' && depth == 0 && (size_t)(e - 1 - s) == klen && strncmp(s, key, klen) == 0) {
                p = skip_ws(p + 1);
                int sign = 1;
                if (*p == '-') {
                    sign = -1;
                    p++;
                }
                if (*p < '0' || *p > '9') {
                    return ALVEOLA_ERR_FORMAT;
                }
                int64_t v = 0;
                int n = 0;
                while (*p >= '0' && *p <= '9') {
                    if (++n > 18) {
                        return ALVEOLA_ERR_FORMAT;
                    }
                    v = v * 10 + (*p - '0');
                    p++;
                }
                if (*p == '.' || *p == 'e' || *p == 'E') {
                    return ALVEOLA_ERR_FORMAT;
                }
                *out = sign * v;
                return ALVEOLA_OK;
            }
            if (*p == ':') {
                p++;
            }
            continue;
        }
        if (*p == '{' || *p == '[') {
            depth++;
        } else if (*p == '}' || *p == ']') {
            if (depth == 0) {
                return ALVEOLA_ERR_FORMAT;
            }
            depth--;
        }
        p++;
    }
    return ALVEOLA_ERR_FORMAT;
}

static bool is_hex64(const char *s)
{
    size_t n = 0;
    for (; s[n] != '\0'; n++) {
        char c = s[n];
        if (!((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f'))) {
            return false;
        }
    }
    return n == 64;
}

static alveola_err_t str_field(const char *json, const char *key, char *out, size_t size)
{
    int n = alveola_json_string(json, key, out, size);
    if (n == -2) {
        return ALVEOLA_ERR_BUFFER;
    }
    return n <= 0 ? ALVEOLA_ERR_FORMAT : ALVEOLA_OK;
}

alveola_err_t alveola_parse_offer(const char *json, alveola_offer_t *out)
{
    alveola_err_t err;
    if ((err = str_field(json, "releaseId", out->release_id, sizeof out->release_id)) != ALVEOLA_OK ||
        (err = str_field(json, "version", out->version, sizeof out->version)) != ALVEOLA_OK ||
        (err = str_field(json, "sha256", out->sha256, sizeof out->sha256)) != ALVEOLA_OK ||
        (err = str_field(json, "imagePath", out->image_path, sizeof out->image_path)) != ALVEOLA_OK ||
        (err = alveola_json_int(json, "secureVersion", &out->secure_version)) != ALVEOLA_OK ||
        (err = alveola_json_int(json, "sizeBytes", &out->size_bytes)) != ALVEOLA_OK) {
        return err;
    }
    alveola_version_t v;
    /* Путь — только на точке входа: устройство не идёт по адресу,
     * подставленному в ответ, на другой хост. */
    if (alveola_version_parse(out->version, &v) != ALVEOLA_OK || !is_hex64(out->sha256) ||
        strncmp(out->image_path, "/api/v1/", 8) != 0 || strstr(out->image_path, "..") != NULL ||
        out->secure_version < 0 || out->secure_version > 16 || out->size_bytes <= 0) {
        return ALVEOLA_ERR_FORMAT;
    }
    return ALVEOLA_OK;
}

alveola_ota_verdict_t alveola_ota_check_offer(const char *running, const alveola_offer_t *o, uint32_t efuse_sv,
                                              int64_t partition_size)
{
    alveola_version_t cur, next;
    if (alveola_version_parse(o->version, &next) != ALVEOLA_OK) {
        return ALVEOLA_OTA_MISMATCH;
    }
    /* Работающая версия не разбирается (сборка разработчика) —
     * обновление принимается: сервер такому устройству предложений не
     * выдаёт, а выданное — решение ответственного за выпуск. */
    if (alveola_version_parse(running, &cur) == ALVEOLA_OK && alveola_version_cmp(&next, &cur) <= 0) {
        return ALVEOLA_OTA_NOT_NEWER;
    }
    if (o->secure_version < (int64_t)efuse_sv) {
        return ALVEOLA_OTA_SECURE_VERSION;
    }
    if (o->size_bytes > partition_size) {
        return ALVEOLA_OTA_TOO_LARGE;
    }
    return ALVEOLA_OTA_ACCEPT;
}

alveola_ota_verdict_t alveola_ota_check_image(const alveola_offer_t *o, const char *img_version,
                                              uint32_t img_secure_version, uint32_t efuse_sv)
{
    if (strcmp(o->version, img_version) != 0 || (int64_t)img_secure_version != o->secure_version) {
        return ALVEOLA_OTA_MISMATCH;
    }
    if (img_secure_version < efuse_sv) {
        return ALVEOLA_OTA_SECURE_VERSION;
    }
    return ALVEOLA_OTA_ACCEPT;
}

const char *alveola_ota_verdict_name(alveola_ota_verdict_t v)
{
    switch (v) {
    case ALVEOLA_OTA_ACCEPT:
        return "ACCEPT";
    case ALVEOLA_OTA_NOT_NEWER:
        return "NOT_NEWER";
    case ALVEOLA_OTA_SECURE_VERSION:
        return "SECURE_VERSION_BELOW_EFUSE";
    case ALVEOLA_OTA_TOO_LARGE:
        return "IMAGE_TOO_LARGE";
    case ALVEOLA_OTA_MISMATCH:
        return "IMAGE_MISMATCH";
    }
    return "UNKNOWN";
}

/* json_text — экранированная строка JSON s не длиннее max символов. */
static int json_text(char *buf, size_t size, const char *s, size_t max)
{
    size_t pos = 0;
    for (size_t i = 0; s[i] != '\0' && i < max; i++) {
        unsigned char c = (unsigned char)s[i];
        char esc[7];
        size_t n;
        if (c == '"' || c == '\\') {
            esc[0] = '\\';
            esc[1] = (char)c;
            n = 2;
        } else if (c < 0x20) {
            n = (size_t)snprintf(esc, sizeof esc, "\\u%04x", c);
        } else {
            esc[0] = (char)c;
            n = 1;
        }
        if (pos + n >= size) {
            return -1;
        }
        memcpy(buf + pos, esc, n);
        pos += n;
    }
    buf[pos] = '\0';
    return (int)pos;
}

int alveola_firmware_report_json(char *buf, size_t size, const char *release_id, const char *outcome,
                                 const char *reason)
{
    char id[48], why[256];
    if (json_text(id, sizeof id, release_id, 40) < 0) {
        return -1;
    }
    int n;
    if (reason != NULL && reason[0] != '\0') {
        if (json_text(why, sizeof why, reason, 200) < 0) {
            return -1;
        }
        n = snprintf(buf, size, "{\"releaseId\":\"%s\",\"outcome\":\"%s\",\"reason\":\"%s\"}", id, outcome, why);
    } else {
        n = snprintf(buf, size, "{\"releaseId\":\"%s\",\"outcome\":\"%s\"}", id, outcome);
    }
    return (n < 0 || (size_t)n >= size) ? -1 : n;
}

alveola_boot_t alveola_ota_boot(bool pending_verify, const char *pending_version, const char *running)
{
    if (pending_version == NULL || pending_version[0] == '\0') {
        /* Образ, записанный не по выкату (по кабелю), тоже подтверждается
         * самопроверкой, но отчитываться не о чем. */
        return pending_verify ? ALVEOLA_BOOT_CONFIRM : ALVEOLA_BOOT_NORMAL;
    }
    if (strcmp(pending_version, running) == 0) {
        return ALVEOLA_BOOT_CONFIRM;
    }
    return ALVEOLA_BOOT_ROLLED_BACK;
}
