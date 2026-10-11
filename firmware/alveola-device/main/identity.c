/*
 * Заводская идентичность устройства — см. identity.h.
 */
#include "identity.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "alveola_pki.h"
#include "driver/uart.h"
#include "esp_log.h"
#include "esp_mac.h"
#include "esp_random.h"
#include "esp_system.h"
#include "mbedtls/entropy.h"
#include "mbedtls/platform_util.h"
#include "nvs.h"
#if CONFIG_ALVEOLA_FACTORY_KEY_DS
#include "esp_efuse.h"
#include "esp_efuse_table.h"
#endif

static const char *TAG = "identity";

/* Пространство NVS заводской идентичности. В сборке партии NVS
 * зашифрован (CONFIG_NVS_ENCRYPTION, ключи — в разделе nvs_keys). */
#define NS "identity"

/* Заводской сертификат с цепочкой — около 2 КБ (RSA-3072 и центр). */
#define CHAIN_MAX 6144

static mbedtls_entropy_context entropy;
static mbedtls_ctr_drbg_context drbg;
static bool drbg_ready;

mbedtls_ctr_drbg_context *identity_drbg(void)
{
    if (!drbg_ready) {
        mbedtls_entropy_init(&entropy);
        mbedtls_ctr_drbg_init(&drbg);
        /* Энтропия mbedTLS в ESP-IDF — аппаратный ГСЧ (esp_fill_random). */
        ESP_ERROR_CHECK(mbedtls_ctr_drbg_seed(&drbg, mbedtls_entropy_func, &entropy,
                                              (const unsigned char *)"alveola", 7) == 0
                            ? ESP_OK
                            : ESP_FAIL);
        drbg_ready = true;
    }
    return &drbg;
}

/* nvs_str читает строку из NVS в кучу. */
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

esp_err_t identity_load(identity_t *out)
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
    err = nvs_str(h, "chain", &out->chain_pem);
#if CONFIG_ALVEOLA_FACTORY_KEY_DS
    if (err == ESP_OK) {
        size_t len = sizeof(esp_ds_data_t);
        out->ds_data = malloc(len);
        err = out->ds_data == NULL ? ESP_ERR_NO_MEM : nvs_get_blob(h, "ds_data", out->ds_data, &len);
    }
    uint8_t key_id = 0;
    if (err == ESP_OK) {
        err = nvs_get_u8(h, "ds_key_id", &key_id);
    }
    out->ds_ctx.esp_ds_data = out->ds_data;
    out->ds_ctx.efuse_key_id = key_id;
    out->ds_ctx.rsa_length_bits = ALVEOLA_PKI_RSA_BITS;
#else
    if (err == ESP_OK) {
        err = nvs_str(h, "dev_key", &out->key_pem);
    }
#endif
    nvs_close(h);
    if (err == ESP_ERR_NVS_NOT_FOUND) {
        return ESP_ERR_NOT_FOUND;
    }
    if (err != ESP_OK) {
        return err;
    }
    if (alveola_pki_cert_cn(out->chain_pem, out->device_id, sizeof out->device_id) != 0) {
        ESP_LOGE(TAG, "CN заводского сертификата не разбирается");
        return ESP_ERR_INVALID_STATE;
    }
    return ESP_OK;
}

void identity_tls(const identity_t *id, esp_http_client_config_t *cfg)
{
    cfg->client_cert_pem = id->chain_pem;
#if CONFIG_ALVEOLA_FACTORY_KEY_DS
    cfg->ds_data = (void *)&id->ds_ctx;
#else
    cfg->client_key_pem = id->key_pem;
#endif
    /* TLS 1.2: периферия DS подписывает только PKCS#1 v1.5, а TLS 1.3
     * требует RSA-PSS (R1.0.3); точка входа принимает 1.2 (R1.1.2). */
    cfg->tls_version = ESP_HTTP_CLIENT_TLS_VER_TLS_1_2;
}

/* ---- Подготовка (станция производства) ---- */

#define CONSOLE UART_NUM_0

/* read_line читает строку консоли (без перевода строки); false — переполнение. */
static bool read_line(char *buf, size_t size)
{
    size_t n = 0;
    for (;;) {
        uint8_t c;
        if (uart_read_bytes(CONSOLE, &c, 1, portMAX_DELAY) != 1) {
            continue;
        }
        if (c == '\r') {
            continue;
        }
        if (c == '\n') {
            buf[n] = '\0';
            return true;
        }
        if (n + 1 >= size) {
            return false;
        }
        buf[n++] = (char)c;
    }
}

/* valid_uuid — строка вида xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx. */
static bool valid_uuid(const char *s)
{
    if (strlen(s) != 36) {
        return false;
    }
    for (int i = 0; i < 36; i++) {
        bool dash = i == 8 || i == 13 || i == 18 || i == 23;
        char c = s[i];
        bool hex = (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f');
        if (dash ? c != '-' : !hex) {
            return false;
        }
    }
    return true;
}

/* read_chain читает заводской сертификат с цепочкой (PEM) до строки «.». */
static esp_err_t read_chain(char *chain, size_t size)
{
    size_t pos = 0;
    char line[128];
    chain[0] = '\0';
    for (;;) {
        if (!read_line(line, sizeof line)) {
            return ESP_ERR_INVALID_SIZE;
        }
        if (strcmp(line, ".") == 0) {
            return pos > 0 ? ESP_OK : ESP_ERR_INVALID_ARG;
        }
        size_t n = strlen(line);
        if (pos + n + 2 > size) {
            return ESP_ERR_INVALID_SIZE;
        }
        memcpy(chain + pos, line, n);
        pos += n;
        chain[pos++] = '\n';
        chain[pos] = '\0';
    }
}

#if CONFIG_ALVEOLA_FACTORY_KEY_DS
/* seal_ds шифрует заводской ключ для периферии DS и прожигает ключ HMAC
 * (R1.0.3, раздел 4.7, шаги 2–4): ключ HMAC порождается, операнды DS
 * шифруются им, ключ прожигается в свободный блок eFuse с назначением
 * HMAC_DOWN_DIGITAL_SIGNATURE (запрет чтения ставит esp_efuse_write_key),
 * затем — WR_DIS_RD_DIS: больше ни один блок нельзя сделать нечитаемым.
 * Ключ HMAC и открытые операнды стираются из памяти. НЕОБРАТИМО. */
static esp_err_t seal_ds(mbedtls_pk_context *key, esp_ds_data_t *ds, uint8_t *key_id)
{
    esp_efuse_block_t blk = esp_efuse_find_unused_key_block();
    if (blk == EFUSE_BLK_KEY_MAX) {
        ESP_LOGE(TAG, "нет свободного блока eFuse для ключа DS");
        return ESP_ERR_NOT_FOUND;
    }
    esp_ds_p_data_t *p = calloc(1, sizeof *p);
    if (p == NULL) {
        return ESP_ERR_NO_MEM;
    }
    uint8_t hmac[32], iv[ESP_DS_IV_LEN];
    esp_fill_random(hmac, sizeof hmac);
    esp_fill_random(iv, sizeof iv);
    const size_t words = ALVEOLA_PKI_RSA_BITS / 32;
    esp_err_t err = ESP_FAIL;
    if (alveola_pki_ds_operands(key, p->Y, p->M, p->Rb, &p->M_prime, words) == 0) {
        p->length = ESP_DS_RSA_3072;
        err = esp_ds_encrypt_params(ds, iv, p, hmac);
    }
    if (err == ESP_OK) {
        err = esp_efuse_write_key(blk, ESP_EFUSE_KEY_PURPOSE_HMAC_DOWN_DIGITAL_SIGNATURE, hmac, sizeof hmac);
    }
    if (err == ESP_OK) {
        err = esp_efuse_write_field_bit(ESP_EFUSE_WR_DIS_RD_DIS);
    }
    mbedtls_platform_zeroize(hmac, sizeof hmac);
    mbedtls_platform_zeroize(p, sizeof *p);
    free(p);
    *key_id = (uint8_t)(blk - EFUSE_BLK_KEY0);
    return err;
}
#endif

esp_err_t identity_provision(void)
{
    ESP_ERROR_CHECK(uart_driver_install(CONSOLE, 2048, 0, 0, NULL, 0));
    uint8_t mac[6];
    ESP_ERROR_CHECK(esp_read_mac(mac, ESP_MAC_WIFI_STA));
    printf("\nALVEOLA: ПОДГОТОВКА ЗАВОДСКОЙ ИДЕНТИЧНОСТИ, MAC %02X:%02X:%02X:%02X:%02X:%02X\n",
           mac[0], mac[1], mac[2], mac[3], mac[4], mac[5]);
    /* device_id — из файла партии (alveola device import) для серийного
     * номера на этикетке: шаблон станции (deploy/pki/factory.tpl) требует
     * CN запроса = device_id. */
    char device_id[40];
    for (;;) {
        printf("ALVEOLA: введите device_id устройства из файла партии:\n");
        if (read_line(device_id, sizeof device_id) && valid_uuid(device_id)) {
            break;
        }
        printf("ALVEOLA: device_id — UUID вида xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx\n");
    }
    printf("ALVEOLA: ключ RSA-%d порождается, около минуты…\n", ALVEOLA_PKI_RSA_BITS);

    mbedtls_ctr_drbg_context *rng = identity_drbg();
    mbedtls_pk_context key;
    mbedtls_pk_init(&key);
    char *csr = malloc(4096);
    char *chain = malloc(CHAIN_MAX);
    esp_err_t err = (csr == NULL || chain == NULL) ? ESP_ERR_NO_MEM : ESP_OK;
    if (err == ESP_OK && alveola_pki_rsa_generate(&key, ALVEOLA_PKI_RSA_BITS, mbedtls_ctr_drbg_random, rng) != 0) {
        err = ESP_FAIL;
    }
    /* Запрос подписан ключом в памяти до его шифрования для DS:
     * доказательство владения для станции (pki.sh factory-cert, R1.1.1). */
    if (err == ESP_OK && alveola_pki_csr_pem(&key, device_id, csr, 4096, mbedtls_ctr_drbg_random, rng) != 0) {
        err = ESP_FAIL;
    }
    while (err == ESP_OK) {
        printf("ALVEOLA: запрос на заводской сертификат:\n%s", csr);
        printf("ALVEOLA: вставьте заводской сертификат с цепочкой (PEM) и строку «.»\n");
        char cn[40];
        err = read_chain(chain, CHAIN_MAX);
        if (err == ESP_OK && alveola_pki_cert_matches(chain, &key) == 1 &&
            alveola_pki_cert_cn(chain, cn, sizeof cn) == 0 && strcmp(cn, device_id) == 0) {
            break;
        }
        printf("ALVEOLA: сертификат не на этот ключ либо CN не %s — повторите\n", device_id);
        err = ESP_OK;
    }

    nvs_handle_t h;
    if (err == ESP_OK) {
        err = nvs_open(NS, NVS_READWRITE, &h);
    }
    if (err == ESP_OK) {
#if CONFIG_ALVEOLA_FACTORY_KEY_DS
        esp_ds_data_t *ds = calloc(1, sizeof *ds);
        uint8_t key_id = 0;
        err = ds == NULL ? ESP_ERR_NO_MEM : seal_ds(&key, ds, &key_id);
        if (err == ESP_OK) {
            err = nvs_set_blob(h, "ds_data", ds, sizeof *ds);
        }
        if (err == ESP_OK) {
            err = nvs_set_u8(h, "ds_key_id", key_id);
        }
        free(ds);
#else
        char *pem = malloc(4096);
        err = pem == NULL ? ESP_ERR_NO_MEM : (alveola_pki_key_pem(&key, pem, 4096) == 0 ? ESP_OK : ESP_FAIL);
        if (err == ESP_OK) {
            err = nvs_set_str(h, "dev_key", pem);
        }
        if (pem != NULL) {
            mbedtls_platform_zeroize(pem, 4096);
            free(pem);
        }
#endif
        if (err == ESP_OK) {
            err = nvs_set_str(h, "chain", chain);
        }
        if (err == ESP_OK) {
            err = nvs_commit(h);
        }
        nvs_close(h);
    }
    mbedtls_pk_free(&key); /* обнуляет закрытый ключ в памяти */
    free(csr);
    free(chain);
    if (err != ESP_OK) {
        printf("ALVEOLA: ПОДГОТОВКА НЕ ЗАВЕРШЕНА: %s\n", esp_err_to_name(err));
        return err;
    }
    printf("ALVEOLA: ПОДГОТОВКА ЗАВЕРШЕНА device_id=%s\n", device_id);
    esp_restart();
    return ESP_OK;
}
