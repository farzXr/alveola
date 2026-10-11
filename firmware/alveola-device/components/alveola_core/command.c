/*
 * alveola_core: команды платформы (R1.2.3) — см. include/alveola_core.h.
 */
#include <stdio.h>
#include <string.h>

#include "alveola_core.h"

alveola_err_t alveola_parse_command(const char *json, alveola_command_t *out)
{
    memset(out, 0, sizeof *out);
    if (alveola_json_string(json, "command_id", out->command_id, sizeof out->command_id) <= 0 ||
        alveola_json_string(json, "kind", out->kind, sizeof out->kind) <= 0) {
        return ALVEOLA_ERR_FORMAT;
    }
    /* Поля полезной нагрузки и срока необязательны: у будущих видов
     * команд их может не быть. */
    if (alveola_json_int(json, "telemetry_interval_sec", &out->telemetry_interval_sec) != ALVEOLA_OK) {
        out->telemetry_interval_sec = 0;
    }
    if (alveola_json_int(json, "expires_at", &out->expires_at) != ALVEOLA_OK) {
        out->expires_at = 0;
    }
    return ALVEOLA_OK;
}

const char *alveola_command_decide(const alveola_command_t *c, int64_t now_ms, int *interval_sec)
{
    if (c->expires_at > 0 && now_ms >= 0 && now_ms > c->expires_at) {
        return "EXPIRED";
    }
    if (strcmp(c->kind, "SET_TELEMETRY_INTERVAL") != 0) {
        return "UNSUPPORTED_KIND";
    }
    if (c->telemetry_interval_sec < ALVEOLA_INTERVAL_MIN_SEC || c->telemetry_interval_sec > ALVEOLA_INTERVAL_MAX_SEC) {
        return "INTERVAL_RANGE";
    }
    *interval_sec = (int)c->telemetry_interval_sec;
    return NULL;
}

int alveola_command_ack_json(char *buf, size_t size, const char *command_id, const char *error, int interval_sec)
{
    int n;
    if (strchr(command_id, '"') != NULL || strchr(command_id, '\\') != NULL) {
        return -1;
    }
    if (error == NULL) {
        n = snprintf(buf, size, "{\"command_id\":\"%s\",\"status\":\"APPLIED\",\"telemetry_interval_sec\":%d}",
                     command_id, interval_sec);
    } else {
        n = snprintf(buf, size, "{\"command_id\":\"%s\",\"status\":\"FAILED\",\"error\":\"%s\"}", command_id, error);
    }
    return (n < 0 || (size_t)n >= size) ? -1 : n;
}
