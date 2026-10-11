/*
 * Операционный сертификат устройства — см. opcert.h.
 */
#include "opcert.h"

#include <stdlib.h>
#include <string.h>

#include "alveola_core.h"
#include "alveola_pki.h"
#include "esp_http_client.h"
#include "esp_log.h"
#include "esp_random.h"
#include "mbedtls/platform_util.h"
#include "nvs.h"

static const char *TAG = "opcert";

/* Пространство NVS операционного сертификата:
 *   key, chain, exp, mqtt — действующий сертификат;
 *   new_key — ключ выпуска, ответ на который ещё не получен: повтор
 *             после обрыва идёт с тем же ключом, и точка входа отвечает
 *             тем же сертификатом (R1.1.3, R1.1.6 — повтор по ключу). */
#define NS "opcert"

#define KEY_MAX 3072
#define RESPONSE_MAX 8192

extern const char server_root_pem[] asm("_binary_server_root_crt_start");

static esp_err_t nvs_str(nvs_handle_t h, const char *key, char **out)
{
    size_t len = 0;
    esp_err_t err = nvs_get_str(h, key, NULL, &len);
    if (err != ESP_OK) {
        return err;
    }
    *out = malloc(len);
    if (*out == NULL) {
        return ESP_ERR_NO_MEM;
    }
    return nvs_get_str(h, key, *out, &len);
}

void opcert_free(opcert_t *c)
{
    if (c->key_pem != NULL) {
        mbedtls_platform_zeroize(c->key_pem, strlen(c->key_pem));
    }
    free(c->key_pem);
    free(c->chain_pem);
    memset(c, 0, sizeof *c);
}

esp_err_t opcert_load(opcert_t *out)
{
    memset(out, 0, sizeof *out);
    nvs_handle_t h;
    esp_err_t err = nvs_open(NS, NVS_READONLY, &h);
    if (err == ESP_ERR_NVS_NOT_FOUND) {
        return ESP_ERR_NOT_FOUND;
    }
    if (err != ESP_OK) {
        return err;
    }
    size_t len = sizeof out->mqtt_uri;
    err = nvs_str(h, "key", &out->key_pem);
    if (err == ESP_OK) {
        err = nvs_str(h, "chain", &out->chain_pem);
    }
    if (err == ESP_OK) {
        err = nvs_get_i64(h, "exp", &out->expires_at);
    }
    if (err == ESP_OK) {
        err = nvs_get_str(h, "mqtt", out->mqtt_uri, &len);
    }
    nvs_close(h);
    if (err != ESP_OK) {
        opcert_free(out);
        return err == ESP_ERR_NVS_NOT_FOUND ? ESP_ERR_NOT_FOUND : err;
    }
    return ESP_OK;
}

/* pending_key — ключ выпуска: прежний неподтверждённый (new_key) либо
 * новый RSA-3072, записанный в NVS ДО запроса. */
static esp_err_t pending_key(nvs_handle_t h, mbedtls_pk_context *pk, char *pem)
{
    mbedtls_ctr_drbg_context *rng = identity_drbg();
    size_t len = KEY_MAX;
    if (nvs_get_str(h, "new_key", pem, &len) == ESP_OK &&
        alveola_pki_key_load(pk, pem, mbedtls_ctr_drbg_random, rng) == 0) {
        ESP_LOGI(TAG, "повтор выпуска с ключом прежней попытки");
        return ESP_OK;
    }
    mbedtls_pk_free(pk);
    mbedtls_pk_init(pk);
    ESP_LOGI(TAG, "новый ключ RSA-%d…", ALVEOLA_PKI_RSA_BITS);
    if (alveola_pki_rsa_generate(pk, ALVEOLA_PKI_RSA_BITS, mbedtls_ctr_drbg_random, rng) != 0 ||
        alveola_pki_key_pem(pk, pem, KEY_MAX) != 0) {
        return ESP_FAIL;
    }
    esp_err_t err = nvs_set_str(h, "new_key", pem);
    return err == ESP_OK ? nvs_commit(h) : err;
}

/* post — POST path точки входа с телом body и клиентским сертификатом
 * tls (заводским либо операционным); ответ — в resp, код — в status. */
static esp_err_t post(const char *path, const char *body, esp_http_client_config_t *tls, char *resp, int *status)
{
    char url[192];
    snprintf(url, sizeof url, "%s/api/v1%s", CONFIG_ALVEOLA_PROVISIONING_URL, path);
    esp_http_client_config_t cfg = *tls;
    cfg.url = url;
    cfg.method = HTTP_METHOD_POST;
    cfg.cert_pem = server_root_pem;
    cfg.timeout_ms = 30000;
    esp_http_client_handle_t c = esp_http_client_init(&cfg);
    if (c == NULL) {
        return ESP_ERR_NO_MEM;
    }
    uint8_t rnd[16];
    char key[37];
    esp_fill_random(rnd, sizeof rnd);
    alveola_uuid4(rnd, key);
    esp_http_client_set_header(c, "Content-Type", "application/json");
    esp_http_client_set_header(c, "Idempotency-Key", key);
    int len = (int)strlen(body);
    esp_err_t err = esp_http_client_open(c, len);
    if (err == ESP_OK && esp_http_client_write(c, body, len) != len) {
        err = ESP_FAIL;
    }
    if (err == ESP_OK && esp_http_client_fetch_headers(c) < 0) {
        err = ESP_FAIL;
    }
    int n = 0;
    while (err == ESP_OK && n < RESPONSE_MAX - 1) {
        int r = esp_http_client_read(c, resp + n, RESPONSE_MAX - 1 - n);
        if (r < 0) {
            err = ESP_FAIL;
        }
        if (r <= 0) {
            break;
        }
        n += r;
    }
    resp[n] = '\0';
    *status = esp_http_client_get_status_code(c);
    esp_http_client_cleanup(c);
    return err;
}

/* enroll — выпуск по пути path (bootstrap либо rotate) с клиентским
 * сертификатом tls; при успехе — новый сертификат в out и в NVS. */
static esp_err_t enroll(const char *path, const char *device_id, esp_http_client_config_t *tls, opcert_t *out)
{
    nvs_handle_t h;
    esp_err_t err = nvs_open(NS, NVS_READWRITE, &h);
    if (err != ESP_OK) {
        return err;
    }
    mbedtls_pk_context pk;
    mbedtls_pk_init(&pk);
    char *pem = malloc(KEY_MAX);
    char *csr = malloc(4096);
    char *body = malloc(6144);
    char *resp = malloc(RESPONSE_MAX);
    alveola_enrollment_t *e = malloc(sizeof *e);
    err = (pem && csr && body && resp && e) ? ESP_OK : ESP_ERR_NO_MEM;
    if (err == ESP_OK) {
        err = pending_key(h, &pk, pem);
    }
    /* Запрос: CN = device_id из заводского сертификата, без расширений
     * (R1.1.3, domain.ParseCSR). */
    if (err == ESP_OK && (alveola_pki_csr_pem(&pk, device_id, csr, 4096, mbedtls_ctr_drbg_random, identity_drbg()) != 0 ||
                          alveola_csr_body_json(body, 6144, csr) < 0)) {
        err = ESP_FAIL;
    }
    int status = 0;
    if (err == ESP_OK) {
        err = post(path, body, tls, resp, &status);
    }
    if (err == ESP_OK && status != 200) {
        ESP_LOGW(TAG, "%s: %d %s", path, status, resp);
        err = status == 401 ? OPCERT_ERR_UNAUTHORIZED : status == 409 ? OPCERT_ERR_CONFLICT : ESP_FAIL;
    }
    if (err == ESP_OK && alveola_parse_enrollment(resp, e) != ALVEOLA_OK) {
        ESP_LOGE(TAG, "%s: ответ не разбирается", path);
        err = ESP_FAIL;
    }
    if (err == ESP_OK && alveola_pki_cert_matches(e->certificate_pem, &pk) != 1) {
        ESP_LOGE(TAG, "%s: сертификат выпущен не на ключ устройства", path);
        err = ESP_FAIL;
    }
    /* Новый сертификат и ключ — одной фиксацией NVS; прежний ключ
     * стирается (R1.0.3, раздел 4.7, шаг 6). */
    if (err == ESP_OK) {
        err = nvs_set_str(h, "key", pem);
    }
    if (err == ESP_OK) {
        err = nvs_set_str(h, "chain", e->certificate_pem);
    }
    if (err == ESP_OK) {
        err = nvs_set_i64(h, "exp", e->expires_at);
    }
    if (err == ESP_OK) {
        err = nvs_set_str(h, "mqtt", e->mqtt_endpoint);
    }
    if (err == ESP_OK) {
        nvs_erase_key(h, "new_key");
        err = nvs_commit(h);
    }
    if (err == ESP_OK) {
        memset(out, 0, sizeof *out);
        out->key_pem = strdup(pem);
        out->chain_pem = strdup(e->certificate_pem);
        out->expires_at = e->expires_at;
        strlcpy(out->mqtt_uri, e->mqtt_endpoint, sizeof out->mqtt_uri);
        err = (out->key_pem && out->chain_pem) ? ESP_OK : ESP_ERR_NO_MEM;
        ESP_LOGI(TAG, "%s: сертификат получен, срок до %lld", path, (long long)e->expires_at);
    }
    nvs_close(h);
    mbedtls_pk_free(&pk);
    if (pem != NULL) {
        mbedtls_platform_zeroize(pem, KEY_MAX);
    }
    free(pem);
    free(csr);
    free(body);
    free(resp);
    free(e);
    return err;
}

esp_err_t opcert_bootstrap(const identity_t *id, opcert_t *out)
{
    esp_http_client_config_t tls = {0};
    identity_tls(id, &tls);
    return enroll("/devices/bootstrap", id->device_id, &tls, out);
}

esp_err_t opcert_rotate(const identity_t *id, const opcert_t *cur, opcert_t *next)
{
    /* Ротация — по действующему операционному сертификату (10f/03). */
    esp_http_client_config_t tls = {
        .client_cert_pem = cur->chain_pem,
        .client_key_pem = cur->key_pem,
    };
    return enroll("/devices/certificate/rotate", id->device_id, &tls, next);
}
