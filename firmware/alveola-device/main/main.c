/*
 * Прошивка тестового устройства Alveola (R0.3.10, поток П).
 *
 * Wi-Fi → точное время (SNTP) → MQTT 5 к слушателю устройств EMQX с
 * токеном тестового контура (R0.3.3) → показания SCD41 раз в
 * CONFIG_ALVEOLA_TELEMETRY_INTERVAL_SEC (FR-18) и признак живости раз в
 * 30 с (FR-18a). Топики — devices/{device_id}/telemetry и
 * devices/{device_id}/heartbeat; чужие брокер отвергает (ACL, R0.3.3).
 *
 * Объём R0: без TLS (порт 1883) и без буфера показаний при потере связи —
 * показание, не принятое брокером, теряется, и buffered всегда false.
 * mTLS с ключом в периферии DS, OTA и буфер — R1.0.3, R1.1.x.
 */
#include <inttypes.h>
#include <stdio.h>
#include <string.h>
#include <sys/time.h>

#include "alveola_core.h"
#include "esp_event.h"
#include "esp_log.h"
#include "esp_netif.h"
#include "esp_netif_sntp.h"
#include "esp_timer.h"
#include "esp_wifi.h"
#include "freertos/FreeRTOS.h"
#include "freertos/event_groups.h"
#include "freertos/task.h"
#include "mqtt_client.h"
#include "nvs_flash.h"
#include "scd41.h"

static const char *TAG = "alveola";

/* Версия прошивки — в каждом показании и признаке живости (поле
 * firmware_version): по ней видно, что устройство обновилось. */
#define FIRMWARE_VERSION "0.1.0"

/* FR-18a: период признака живости фиксирован и от интервала показаний не
 * зависит. */
#define HEARTBEAT_PERIOD_SEC 30

/* Показания старше пятилетней давности — часы ещё не синхронизированы
 * (после включения ESP32 считает время от 1970 года). */
#define TIME_VALID_AFTER_UNIX 1735689600 /* 2025-01-01 */

#define WIFI_CONNECTED_BIT BIT0
#define MQTT_CONNECTED_BIT BIT1

static EventGroupHandle_t state;
static esp_mqtt_client_handle_t mqtt;
static char topic_telemetry[96];
static char topic_heartbeat[96];

/* now_ms — время по часам устройства, мс UTC; -1 — часы не
 * синхронизированы (поле не передаётся, опорное время — received_at). */
static int64_t now_ms(void)
{
    struct timeval tv;
    gettimeofday(&tv, NULL);
    if (tv.tv_sec < TIME_VALID_AFTER_UNIX) {
        return -1;
    }
    return (int64_t)tv.tv_sec * 1000 + tv.tv_usec / 1000;
}

static void wifi_event(void *arg, esp_event_base_t base, int32_t id, void *data)
{
    if (base == WIFI_EVENT && id == WIFI_EVENT_STA_START) {
        esp_wifi_connect();
    } else if (base == WIFI_EVENT && id == WIFI_EVENT_STA_DISCONNECTED) {
        xEventGroupClearBits(state, WIFI_CONNECTED_BIT);
        ESP_LOGW(TAG, "Wi-Fi: связь потеряна, повторное подключение");
        esp_wifi_connect();
    } else if (base == IP_EVENT && id == IP_EVENT_STA_GOT_IP) {
        ip_event_got_ip_t *ev = (ip_event_got_ip_t *)data;
        ESP_LOGI(TAG, "Wi-Fi: адрес " IPSTR, IP2STR(&ev->ip_info.ip));
        xEventGroupSetBits(state, WIFI_CONNECTED_BIT);
    }
}

static void wifi_start(void)
{
    ESP_ERROR_CHECK(esp_netif_init());
    ESP_ERROR_CHECK(esp_event_loop_create_default());
    esp_netif_create_default_wifi_sta();
    wifi_init_config_t init = WIFI_INIT_CONFIG_DEFAULT();
    ESP_ERROR_CHECK(esp_wifi_init(&init));
    ESP_ERROR_CHECK(esp_event_handler_register(WIFI_EVENT, ESP_EVENT_ANY_ID, wifi_event, NULL));
    ESP_ERROR_CHECK(esp_event_handler_register(IP_EVENT, IP_EVENT_STA_GOT_IP, wifi_event, NULL));
    wifi_config_t cfg = {0};
    strlcpy((char *)cfg.sta.ssid, CONFIG_ALVEOLA_WIFI_SSID, sizeof cfg.sta.ssid);
    strlcpy((char *)cfg.sta.password, CONFIG_ALVEOLA_WIFI_PASSWORD, sizeof cfg.sta.password);
    cfg.sta.threshold.authmode = WIFI_AUTH_WPA2_PSK;
    ESP_ERROR_CHECK(esp_wifi_set_mode(WIFI_MODE_STA));
    ESP_ERROR_CHECK(esp_wifi_set_config(WIFI_IF_STA, &cfg));
    ESP_ERROR_CHECK(esp_wifi_start());
}

static void time_sync(void)
{
    esp_sntp_config_t cfg = ESP_NETIF_SNTP_DEFAULT_CONFIG(CONFIG_ALVEOLA_SNTP_SERVER);
    esp_netif_sntp_init(&cfg);
    if (esp_netif_sntp_sync_wait(pdMS_TO_TICKS(15000)) != ESP_OK) {
        /* Не фатально: показания уходят без measured_at, а SNTP
         * продолжает попытки в фоне. */
        ESP_LOGW(TAG, "время не синхронизировано за 15 с; measured_at не передаётся");
    }
}

static void mqtt_event(void *arg, esp_event_base_t base, int32_t id, void *data)
{
    esp_mqtt_event_handle_t ev = data;
    switch ((esp_mqtt_event_id_t)id) {
    case MQTT_EVENT_CONNECTED:
        ESP_LOGI(TAG, "MQTT: подключено к %s", CONFIG_ALVEOLA_MQTT_URI);
        xEventGroupSetBits(state, MQTT_CONNECTED_BIT);
        break;
    case MQTT_EVENT_DISCONNECTED:
        xEventGroupClearBits(state, MQTT_CONNECTED_BIT);
        ESP_LOGW(TAG, "MQTT: отключено, клиент переподключится сам");
        break;
    case MQTT_EVENT_PUBLISHED:
        ESP_LOGD(TAG, "MQTT: брокер подтвердил msg_id=%d", ev->msg_id);
        break;
    case MQTT_EVENT_ERROR:
        /* Отказ токена — CONNACK с кодом причины (MQTT 5): 0x86 — неверное
         * имя или пароль, 0x87 — не авторизован. */
        if (ev->error_handle->error_type == MQTT_ERROR_TYPE_CONNECTION_REFUSED) {
            ESP_LOGE(TAG, "MQTT: брокер отверг подключение, код 0x%x — проверьте токен и device_id",
                     ev->error_handle->connect_return_code);
        } else {
            ESP_LOGE(TAG, "MQTT: ошибка транспорта");
        }
        break;
    default:
        break;
    }
}

static void mqtt_start(void)
{
    snprintf(topic_telemetry, sizeof topic_telemetry, "devices/%s/telemetry", CONFIG_ALVEOLA_DEVICE_ID);
    snprintf(topic_heartbeat, sizeof topic_heartbeat, "devices/%s/heartbeat", CONFIG_ALVEOLA_DEVICE_ID);
    esp_mqtt_client_config_t cfg = {
        .broker.address.uri = CONFIG_ALVEOLA_MQTT_URI,
        /* Идентификатор клиента обязан совпадать с subject токена:
         * слушатель устройств сверяет их (verify_claims, R0.3.3). */
        .credentials = {
            .client_id = CONFIG_ALVEOLA_DEVICE_ID,
            .username = CONFIG_ALVEOLA_DEVICE_ID,
            .authentication.password = CONFIG_ALVEOLA_DEVICE_TOKEN,
        },
        .session = {
            .protocol_ver = MQTT_PROTOCOL_V_5,
            .keepalive = 60,
        },
    };
    mqtt = esp_mqtt_client_init(&cfg);
    ESP_ERROR_CHECK(esp_mqtt_client_register_event(mqtt, ESP_EVENT_ANY_ID, mqtt_event, NULL));
    ESP_ERROR_CHECK(esp_mqtt_client_start(mqtt));
}

/* publish — QoS 1: брокер подтверждает приём (PUBACK). Без связи
 * показание не ставится в очередь клиента: буфер — R1. */
static void publish(const char *topic, const char *body, int len)
{
    if ((xEventGroupGetBits(state) & MQTT_CONNECTED_BIT) == 0) {
        ESP_LOGW(TAG, "нет связи с брокером, сообщение в %s пропущено", topic);
        return;
    }
    if (esp_mqtt_client_publish(mqtt, topic, body, len, 1, 0) < 0) {
        ESP_LOGW(TAG, "публикация в %s не принята клиентом", topic);
    }
}

static void telemetry_task(void *arg)
{
    const int64_t interval_us = (int64_t)CONFIG_ALVEOLA_TELEMETRY_INTERVAL_SEC * 1000000;
    alveola_reading_t last = {0};
    bool have = false;
    int64_t next_send_us = 0;
    for (;;) {
        alveola_reading_t r;
        esp_err_t err = scd41_read(&r);
        if (err == ESP_OK) {
            last = r;
            have = true;
        } else if (err != ESP_ERR_NOT_FINISHED) {
            ESP_LOGW(TAG, "SCD41: %s", esp_err_to_name(err));
        }
        /* Отправляется последнее измерение: датчик меряет раз в 5 с,
         * интервал передачи — от 10 с (FR-18). */
        int64_t now_us = esp_timer_get_time();
        if (have && now_us >= next_send_us) {
            char body[192];
            int n = alveola_telemetry_json(body, sizeof body, &last, now_ms(), FIRMWARE_VERSION, false);
            if (n > 0) {
                publish(topic_telemetry, body, n);
                ESP_LOGI(TAG, "показание: %s", body);
            }
            next_send_us = now_us + interval_us;
        }
        vTaskDelay(pdMS_TO_TICKS(5000));
    }
}

static void heartbeat_task(void *arg)
{
    for (;;) {
        wifi_ap_record_t ap;
        int rssi = esp_wifi_sta_get_ap_info(&ap) == ESP_OK ? ap.rssi : 0;
        char body[160];
        int n = alveola_heartbeat_json(body, sizeof body, now_ms(), FIRMWARE_VERSION,
                                       esp_timer_get_time() / 1000000, rssi);
        if (n > 0) {
            publish(topic_heartbeat, body, n);
        }
        vTaskDelay(pdMS_TO_TICKS(HEARTBEAT_PERIOD_SEC * 1000));
    }
}

void app_main(void)
{
    esp_err_t err = nvs_flash_init();
    if (err == ESP_ERR_NVS_NO_FREE_PAGES || err == ESP_ERR_NVS_NEW_VERSION_FOUND) {
        ESP_ERROR_CHECK(nvs_flash_erase());
        err = nvs_flash_init();
    }
    ESP_ERROR_CHECK(err);
    if (strlen(CONFIG_ALVEOLA_DEVICE_ID) == 0 || strlen(CONFIG_ALVEOLA_DEVICE_TOKEN) == 0) {
        ESP_LOGE(TAG, "не заданы device_id и токен (idf.py menuconfig → Alveola)");
        return;
    }
    state = xEventGroupCreate();
    ESP_ERROR_CHECK(scd41_init(CONFIG_ALVEOLA_I2C_SDA_GPIO, CONFIG_ALVEOLA_I2C_SCL_GPIO));
    wifi_start();
    xEventGroupWaitBits(state, WIFI_CONNECTED_BIT, pdFALSE, pdTRUE, portMAX_DELAY);
    time_sync();
    mqtt_start();
    xTaskCreate(telemetry_task, "telemetry", 4096, NULL, 5, NULL);
    xTaskCreate(heartbeat_task, "heartbeat", 3072, NULL, 4, NULL);
}
