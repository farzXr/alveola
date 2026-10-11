/*
 * Заводская идентичность устройства (R1.1.7; решение ОВ-10, R1.0.3):
 * заводской сертификат с цепочкой и ключ, которым устройство проходит
 * первичный выпуск операционного сертификата (R1.1.3).
 *
 * Партия пилота (CONFIG_ALVEOLA_FACTORY_KEY_DS): ключ RSA-3072 — в
 * периферии DS, в NVS — только зашифрованные операнды DS и номер блока
 * eFuse с ключом HMAC. Платы разработки: ключ в NVS (PEM).
 */
#pragma once

#include <stdint.h>

#include "esp_err.h"
#include "esp_http_client.h"
#include "mbedtls/ctr_drbg.h"
#if CONFIG_ALVEOLA_FACTORY_KEY_DS
#include "esp_ds.h"
#include "esp_ds/esp_ds_rsa.h"
#endif

/* Заводская идентичность, загруженная из NVS. */
typedef struct {
    /* Заводской сертификат с цепочкой (PEM), в куче. */
    char *chain_pem;
    /* device_id — CN заводского сертификата (R1.1.1). */
    char device_id[40];
#if CONFIG_ALVEOLA_FACTORY_KEY_DS
    esp_ds_data_t *ds_data;
    esp_ds_data_ctx_t ds_ctx;
#else
    char *key_pem;
#endif
} identity_t;

/* ГСЧ mbedTLS (ctr_drbg поверх аппаратного источника энтропии), общий
 * для подготовки и выпуска. */
mbedtls_ctr_drbg_context *identity_drbg(void);

/* Загружает заводскую идентичность. ESP_ERR_NOT_FOUND — устройство не
 * подготовлено (identity_provision). */
esp_err_t identity_load(identity_t *out);

/* Подготовка заводской идентичности на станции производства (R1.0.3,
 * раздел 4.4, шаг 8) — через консоль UART: device_id из файла партии,
 * ключ RSA-3072, запрос на сертификат (CN = device_id) в консоль,
 * заводской сертификат с цепочкой из консоли, затем
 * (CONFIG_ALVEOLA_FACTORY_KEY_DS) ключ HMAC в eFuse и операнды DS в NVS.
 * Возвращается только при ошибке; при успехе перезагружает устройство. */
esp_err_t identity_provision(void);

/* Параметры TLS клиента заводским сертификатом для esp_http_client. */
void identity_tls(const identity_t *id, esp_http_client_config_t *cfg);
