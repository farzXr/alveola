/*
 * Обновление прошивки по воздуху — см. ota.h.
 *
 * Решение реализации: загрузка — низкоуровневым API esp_ota_* (на нём
 * построен esp_https_ota), потоком из esp_http_client. esp_https_ota не
 * даёт сверить SHA-256 файла с предложением ДО переключения партиции, а
 * описание приложения — до первой записи; здесь обе проверки выполняются
 * прошивкой: описание (версия, secure_version против eFuse) — по первым
 * байтам, контрольная сумма и длина — перед esp_ota_end. Сам esp_ota_end
 * проверяет образ, а в сборке с Secure Boot v2 — и его подпись (вторая из
 * трёх проверок подписи, R1.0.3, раздел 4.6.1).
 */
#include "ota.h"

#include <inttypes.h>
#include <stdlib.h>
#include <string.h>

#include "alveola_core.h"
#include "esp_app_desc.h"
#include "esp_app_format.h"
#include "esp_efuse.h"
#include "esp_http_client.h"
#include "esp_log.h"
#include "esp_ota_ops.h"
#include "esp_system.h"
#include "freertos/task.h"
#include "mbedtls/sha256.h"
#include "nvs.h"

static const char *TAG = "ota";

/* Незавершённое обновление: выпуск и версия, записанные перед
 * перезагрузкой в новый образ, — основание отчёта после загрузки. */
#define NS "ota"

#define RESPONSE_MAX 2048
#define CHUNK 4096
/* Описание приложения — после заголовка образа и первого сегмента. */
#define APP_DESC_AT (sizeof(esp_image_header_t) + sizeof(esp_image_segment_header_t))
#define HEAD_LEN (APP_DESC_AT + sizeof(esp_app_desc_t))

extern const char server_root_pem[] asm("_binary_server_root_crt_start");

static ota_credentials_fn s_creds;
static ota_restart_fn s_restart;
static EventGroupHandle_t s_state;
static EventBits_t s_mqtt_bit;

/* Состояние после загрузки (ota_boot): ждёт ли образ самопроверки и
 * какой отчёт отправить. */
static volatile bool s_confirm_pending;
static char s_pending_release[40];
static char s_report_outcome[16]; /* succeeded, rolledBack; пусто — нет */
static char s_report_reason[48];
static volatile bool s_report_ready;

const char *ota_running_version(void)
{
    return esp_app_get_description()->version;
}

static void pending_load(char *release, size_t rsize, char *version, size_t vsize)
{
    release[0] = version[0] = '\0';
    nvs_handle_t h;
    if (nvs_open(NS, NVS_READONLY, &h) != ESP_OK) {
        return;
    }
    if (nvs_get_str(h, "release", release, &rsize) != ESP_OK || nvs_get_str(h, "version", version, &vsize) != ESP_OK) {
        release[0] = version[0] = '\0';
    }
    nvs_close(h);
}

static esp_err_t pending_save(const char *release, const char *version)
{
    nvs_handle_t h;
    esp_err_t err = nvs_open(NS, NVS_READWRITE, &h);
    if (err != ESP_OK) {
        return err;
    }
    err = nvs_set_str(h, "release", release);
    if (err == ESP_OK) {
        err = nvs_set_str(h, "version", version);
    }
    if (err == ESP_OK) {
        err = nvs_commit(h);
    }
    nvs_close(h);
    return err;
}

static void pending_clear(void)
{
    nvs_handle_t h;
    if (nvs_open(NS, NVS_READWRITE, &h) == ESP_OK) {
        nvs_erase_all(h);
        nvs_commit(h);
        nvs_close(h);
    }
}

void ota_boot(void)
{
    const esp_partition_t *running = esp_ota_get_running_partition();
    esp_ota_img_states_t state = ESP_OTA_IMG_UNDEFINED;
    bool pending_verify = esp_ota_get_state_partition(running, &state) == ESP_OK && state == ESP_OTA_IMG_PENDING_VERIFY;
    char version[32];
    pending_load(s_pending_release, sizeof s_pending_release, version, sizeof version);
    switch (alveola_ota_boot(pending_verify, version, ota_running_version())) {
    case ALVEOLA_BOOT_NORMAL:
        break;
    case ALVEOLA_BOOT_CONFIRM:
        ESP_LOGI(TAG, "образ %s ждёт самопроверки: подключение к брокеру и подтверждённая публикация",
                 ota_running_version());
        s_confirm_pending = pending_verify;
        if (!pending_verify && s_pending_release[0] != '\0') {
            /* Образ уже подтверждён, а отчёт не ушёл (питание пропало). */
            strlcpy(s_report_outcome, "succeeded", sizeof s_report_outcome);
            s_report_ready = true;
        }
        break;
    case ALVEOLA_BOOT_ROLLED_BACK: {
        /* Работает прежняя версия: новый образ не подтвердил себя (сброс
         * до самопроверки) либо не загрузился — загрузчик откатил его. */
        const esp_partition_t *invalid = esp_ota_get_last_invalid_partition();
        ESP_LOGW(TAG, "обновление до %s откатилось, работает %s (раздел %s)", version, ota_running_version(),
                 invalid != NULL ? invalid->label : "?");
        strlcpy(s_report_outcome, "rolledBack", sizeof s_report_outcome);
        strlcpy(s_report_reason, "ESP_OTA_IMG_ABORTED", sizeof s_report_reason);
        s_report_ready = true;
        break;
    }
    }
}

void ota_on_published(void)
{
    if (!s_confirm_pending) {
        return;
    }
    s_confirm_pending = false;
#if CONFIG_ALVEOLA_OTA_SKIP_SELF_TEST
    /* Сборка для испытания отката (R1.0.3, раздел 4.6.3, № 3): образ не
     * подтверждается, и после сброса загрузчик возвращает прежний. */
    ESP_LOGW(TAG, "самопроверка отключена (ALVEOLA_OTA_SKIP_SELF_TEST): образ НЕ подтверждается");
    return;
#else
    esp_err_t err = esp_ota_mark_app_valid_cancel_rollback();
    if (err != ESP_OK) {
        ESP_LOGE(TAG, "подтверждение образа: %s", esp_err_to_name(err));
        return;
    }
    /* С anti-rollback подтверждение повышает SECURE_VERSION в eFuse до
     * secure_version образа: прежние образы больше не запустятся. */
    ESP_LOGI(TAG, "образ %s подтверждён, secure_version eFuse = %" PRIu32, ota_running_version(),
             esp_efuse_read_secure_version());
    if (s_pending_release[0] != '\0') {
        strlcpy(s_report_outcome, "succeeded", sizeof s_report_outcome);
        s_report_reason[0] = '\0';
        s_report_ready = true;
    }
#endif
}

/* request — запрос к точке входа (путь /api/v1/…) с операционным
 * сертификатом; тело ответа — в resp (до RESPONSE_MAX), код — в status. */
static esp_err_t request(esp_http_client_method_t method, const char *path, const char *body, char *resp, int *status)
{
    char url[256];
    snprintf(url, sizeof url, "%s%s", CONFIG_ALVEOLA_PROVISIONING_URL, path);
    char *chain = NULL, *key = NULL;
    s_creds(&chain, &key);
    if (chain == NULL || key == NULL) {
        free(chain);
        free(key);
        return ESP_ERR_NO_MEM;
    }
    esp_http_client_config_t cfg = {
        .url = url,
        .method = method,
        .cert_pem = server_root_pem,
        .client_cert_pem = chain,
        .client_key_pem = key,
        .timeout_ms = 30000,
    };
    esp_http_client_handle_t c = esp_http_client_init(&cfg);
    esp_err_t err = c != NULL ? ESP_OK : ESP_ERR_NO_MEM;
    int len = body != NULL ? (int)strlen(body) : 0;
    if (err == ESP_OK && body != NULL) {
        esp_http_client_set_header(c, "Content-Type", "application/json");
    }
    if (err == ESP_OK) {
        err = esp_http_client_open(c, len);
    }
    if (err == ESP_OK && len > 0 && esp_http_client_write(c, body, len) != len) {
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
    if (c != NULL) {
        *status = esp_http_client_get_status_code(c);
        esp_http_client_cleanup(c);
    }
    free(chain);
    free(key);
    return err;
}

/* report — отчёт reportFirmwareUpdate. 204 — принят; 404 — сервер
 * этого выпуска устройству не предлагал (выкат отменён): повторять
 * бессмысленно. Иначе — повтор при следующем подключении. */
static bool report(const char *release, const char *outcome, const char *reason)
{
    char body[384], resp[RESPONSE_MAX];
    int status = 0;
    if (alveola_firmware_report_json(body, sizeof body, release, outcome, reason) < 0) {
        return true;
    }
    esp_err_t err = request(HTTP_METHOD_POST, "/api/v1/devices/firmware/report", body, resp, &status);
    if (err != ESP_OK || (status != 204 && status != 404)) {
        ESP_LOGW(TAG, "отчёт %s не принят (%s, %d)", outcome, esp_err_to_name(err), status);
        return false;
    }
    ESP_LOGI(TAG, "отчёт об обновлении: %s (%d)", outcome, status);
    return true;
}

/* sha256_hex — шестнадцатеричная запись дайджеста. */
static void sha256_hex(const unsigned char sum[32], char out[65])
{
    static const char hex[] = "0123456789abcdef";
    for (int i = 0; i < 32; i++) {
        out[2 * i] = hex[sum[i] >> 4];
        out[2 * i + 1] = hex[sum[i] & 0x0F];
    }
    out[64] = '\0';
}

/* install — загрузка образа предложения o в неактивную партицию и
 * переключение на неё. Возвращает причину отказа (имя esp_err или
 * решения) либо NULL — успех, перезагрузка следует. */
static const char *install(const alveola_offer_t *o, const esp_partition_t *part)
{
    char url[256];
    snprintf(url, sizeof url, "%s%s", CONFIG_ALVEOLA_PROVISIONING_URL, o->image_path);
    char *chain = NULL, *key = NULL;
    s_creds(&chain, &key);
    unsigned char *buf = malloc(CHUNK);
    if (chain == NULL || key == NULL || buf == NULL) {
        free(chain);
        free(key);
        free(buf);
        return "ESP_ERR_NO_MEM";
    }
    esp_http_client_config_t cfg = {
        .url = url,
        .cert_pem = server_root_pem,
        .client_cert_pem = chain,
        .client_key_pem = key,
        .timeout_ms = 60000,
        .buffer_size = 2048,
    };
    const char *why = NULL;
    esp_ota_handle_t ota = 0;
    bool begun = false;
    mbedtls_sha256_context sha;
    mbedtls_sha256_init(&sha);
    mbedtls_sha256_starts(&sha, 0);
    esp_http_client_handle_t c = esp_http_client_init(&cfg);
    if (c == NULL || esp_http_client_open(c, 0) != ESP_OK || esp_http_client_fetch_headers(c) < 0) {
        why = "ESP_ERR_HTTP_CONNECT";
    } else if (esp_http_client_get_status_code(c) != 200) {
        why = "HTTP_STATUS";
    }
    int64_t total = 0;
    size_t head = 0;
    while (why == NULL) {
        int r = esp_http_client_read(c, (char *)buf + head, CHUNK - (int)head);
        if (r < 0) {
            why = "ESP_ERR_HTTP_FETCH";
            break;
        }
        if (r == 0 && head == 0) {
            break;
        }
        head += (size_t)r;
        if (!begun) {
            if (head < HEAD_LEN && r > 0) {
                continue; /* описание приложения ещё не прочитано целиком */
            }
            if (head < HEAD_LEN) {
                why = "IMAGE_TOO_SHORT";
                break;
            }
            const esp_app_desc_t *d = (const esp_app_desc_t *)(buf + APP_DESC_AT);
            alveola_ota_verdict_t v = d->magic_word == ESP_APP_DESC_MAGIC_WORD
                                          ? alveola_ota_check_image(o, d->version, d->secure_version,
                                                                    esp_efuse_read_secure_version())
                                          : ALVEOLA_OTA_MISMATCH;
            if (v != ALVEOLA_OTA_ACCEPT) {
                why = alveola_ota_verdict_name(v);
                break;
            }
            esp_err_t err = esp_ota_begin(part, OTA_WITH_SEQUENTIAL_WRITES, &ota);
            if (err != ESP_OK) {
                why = esp_err_to_name(err);
                break;
            }
            begun = true;
        }
        if (total + (int64_t)head > o->size_bytes) {
            why = "IMAGE_SIZE";
            break;
        }
        mbedtls_sha256_update(&sha, buf, head);
        esp_err_t err = esp_ota_write(ota, buf, head);
        if (err != ESP_OK) {
            why = esp_err_to_name(err);
            break;
        }
        total += (int64_t)head;
        head = 0;
        if (r == 0) {
            break;
        }
    }
    unsigned char sum[32];
    char hex[65];
    mbedtls_sha256_finish(&sha, sum);
    mbedtls_sha256_free(&sha);
    sha256_hex(sum, hex);
    if (why == NULL && (total != o->size_bytes || strcmp(hex, o->sha256) != 0)) {
        why = "SHA256_MISMATCH";
    }
    if (why == NULL) {
        /* Проверка образа, а с Secure Boot v2 — и подписи. */
        esp_err_t err = esp_ota_end(ota);
        begun = false;
        if (err == ESP_OK) {
            err = esp_ota_set_boot_partition(part);
        }
        if (err != ESP_OK) {
            why = esp_err_to_name(err);
        }
    }
    if (begun) {
        esp_ota_abort(ota);
    }
    if (c != NULL) {
        esp_http_client_cleanup(c);
    }
    free(buf);
    free(chain);
    free(key);
    return why;
}

/* check_and_update — проверка обновления; при предложении — загрузка,
 * переключение и перезагрузка (не возвращается). */
static void check_and_update(void)
{
    char path[160], resp[RESPONSE_MAX];
    int status = 0;
    snprintf(path, sizeof path, "/api/v1/devices/firmware/update?currentVersion=%s", ota_running_version());
    esp_err_t err = request(HTTP_METHOD_GET, path, NULL, resp, &status);
    if (err != ESP_OK || (status != 200 && status != 204)) {
        ESP_LOGW(TAG, "проверка обновления не удалась (%s, %d)", esp_err_to_name(err), status);
        return;
    }
    if (status == 204) {
        ESP_LOGI(TAG, "обновлений нет (%s)", ota_running_version());
        return;
    }
    alveola_offer_t *o = calloc(1, sizeof *o);
    if (o == NULL) {
        return;
    }
    if (alveola_parse_offer(resp, o) != ALVEOLA_OK) {
        ESP_LOGE(TAG, "предложение не разбирается: %s", resp);
        free(o);
        return;
    }
    const esp_partition_t *part = esp_ota_get_next_update_partition(NULL);
    alveola_ota_verdict_t v = part == NULL ? ALVEOLA_OTA_TOO_LARGE
                                           : alveola_ota_check_offer(ota_running_version(), o,
                                                                     esp_efuse_read_secure_version(), part->size);
    const char *why = v == ALVEOLA_OTA_ACCEPT ? NULL : alveola_ota_verdict_name(v);
    if (why == NULL) {
        ESP_LOGI(TAG, "обновление %s → %s в раздел %s", ota_running_version(), o->version, part->label);
        why = install(o, part);
    }
    if (why != NULL) {
        ESP_LOGE(TAG, "обновление до %s отклонено: %s", o->version, why);
        report(o->release_id, "failed", why);
        free(o);
        return;
    }
    if (pending_save(o->release_id, o->version) != ESP_OK) {
        ESP_LOGW(TAG, "запись незавершённого обновления не удалась: отчёта после перезагрузки не будет");
    }
    ESP_LOGI(TAG, "образ %s записан, перезагрузка", o->version);
    free(o);
    s_restart();
    vTaskDelay(pdMS_TO_TICKS(1000));
    esp_restart();
}

static void ota_task(void *arg)
{
    for (;;) {
        xEventGroupWaitBits(s_state, s_mqtt_bit, pdFALSE, pdTRUE, portMAX_DELAY);
        if (s_report_ready) {
            if (!report(s_pending_release, s_report_outcome, s_report_reason)) {
                /* Пока отчёт не принят, новой проверки нет: сервер ещё
                 * считает образ предложенным и предложил бы откатившийся
                 * образ снова. */
                vTaskDelay(pdMS_TO_TICKS(60000));
                continue;
            }
            s_report_ready = false;
            s_pending_release[0] = '\0';
            pending_clear();
        }
        if (s_confirm_pending) {
            /* Пока новый образ не подтвердил себя, следующего обновления
             * не ставится: откат вернул бы не тот образ. */
            vTaskDelay(pdMS_TO_TICKS(10000));
            continue;
        }
        check_and_update();
        vTaskDelay(pdMS_TO_TICKS((uint32_t)CONFIG_ALVEOLA_OTA_CHECK_HOURS * 3600 * 1000));
    }
}

void ota_start(ota_credentials_fn creds, ota_restart_fn before_restart, EventGroupHandle_t state, EventBits_t mqtt_bit)
{
    s_creds = creds;
    s_restart = before_restart;
    s_state = state;
    s_mqtt_bit = mqtt_bit;
    /* TLS с ключом RSA-3072 и SHA-256 образа — стек как у задачи ротации. */
    xTaskCreate(ota_task, "ota", 10240, NULL, 3, NULL);
}
