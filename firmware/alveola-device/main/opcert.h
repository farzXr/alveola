/*
 * Операционный сертификат устройства (R1.1.7): первичный выпуск по
 * заводскому сертификату (bootstrapDevice, R1.1.3) и ротация по
 * операционному (rotateDeviceCertificate, R1.1.6). Ключ RSA-3072
 * порождается на устройстве при каждом выпуске и хранится в NVS
 * (зашифрованном в сборке партии; решение ОВ-10, R1.0.3).
 */
#pragma once

#include <stdint.h>

#include "esp_err.h"
#include "identity.h"

/* Операционный сертификат с ключом и адресом брокера. */
typedef struct {
    char *key_pem;   /* закрытый ключ (PEM), в куче */
    char *chain_pem; /* сертификат с цепочкой (PEM), в куче */
    int64_t expires_at;
    char mqtt_uri[128];
} opcert_t;

/* Ответ точки входа: 401 — сертификат соединения недействителен
 * (отозван, истёк); 409 — повторный выпуск привязанного устройства либо
 * ротация раньше окна. */
#define OPCERT_ERR_UNAUTHORIZED ESP_ERR_INVALID_STATE
#define OPCERT_ERR_CONFLICT ESP_ERR_INVALID_VERSION

/* Загружает действующий сертификат из NVS; ESP_ERR_NOT_FOUND — его нет. */
esp_err_t opcert_load(opcert_t *out);

/* Первичный выпуск по заводской идентичности id (с новым ключом); out —
 * пустая структура. */
esp_err_t opcert_bootstrap(const identity_t *id, opcert_t *out);

/* Ротация действующего сертификата cur на новый ключ: новый — в next (и в
 * NVS). cur не меняется: его буферы держит работающий клиент MQTT, и
 * освобождать их можно только после перезапуска клиента с next. */
esp_err_t opcert_rotate(const identity_t *id, const opcert_t *cur, opcert_t *next);

/* Освобождает буферы. */
void opcert_free(opcert_t *c);
