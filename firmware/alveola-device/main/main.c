/*
 * Прошивка тестового устройства Alveola (R0.3.10, поток П; R1.1.7).
 *
 * Подготовка (один раз, на станции производства): заводская идентичность
 * — ключ RSA-3072 (в периферии DS у партии) и заводской сертификат
 * (main/identity.c). Далее при каждом включении: Wi-Fi → точное время
 * (SNTP) → операционный сертификат: первичный выпуск на точке входа
 * устройств по заводскому сертификату (R1.1.3), ротация по операционному
 * за 14 суток до истечения (R1.1.6; main/opcert.c) → MQTT 5 по mTLS к
 * слушателю устройств EMQX (8883, R1.1.4; адрес — из ответа выпуска) →
 * показания SCD41 раз в CONFIG_ALVEOLA_TELEMETRY_INTERVAL_SEC (FR-18; меняет
 * команда платформы, R1.2.3) и
 * признак живости раз в 30 с (FR-18a). Топики — devices/{device_id}/…;
 * идентификатор клиента брокер берёт из CN сертификата.
 *
 * Доверие к точке входа и брокеру — корень серверов, встроенный в образ
 * (main/certs/server-root.crt). Обновление по воздуху — main/ota.c
 * (R1.2.2): проверка на сервере OTA, A/B, самопроверка после подключения
 * к брокеру. При потере связи показания копятся в буфере (240 — 2 ч при
 * 30 с) и досылаются с отметкой «из буфера» (FR-18b, R1.2.4).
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
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "identity.h"
#include "mqtt_client.h"
#include "nvs.h"
#include "nvs_flash.h"
#include "opcert.h"
#include "ota.h"
#include "scd41.h"

static const char *TAG = "alveola";

/* FR-18a: период признака живости фиксирован и от интервала показаний не
 * зависит. */
#define HEARTBEAT_PERIOD_SEC 30

/* Показания старше пятилетней давности — часы ещё не синхронизированы
 * (после включения ESP32 считает время от 1970 года). */
#define TIME_VALID_AFTER_UNIX 1735689600 /* 2025-01-01 */

#define WIFI_CONNECTED_BIT BIT0
#define MQTT_CONNECTED_BIT BIT1
/* Брокер подтвердил публикацию показания из буфера (R1.2.4). */
#define BUFFER_ACK_BIT BIT2

/* Буфер показаний при потере связи (FR-18b, R1.2.4): только задача
 * показаний; msg_id ожидающей подтверждения публикации из буфера — для
 * обработчика события. */
static alveola_buffer_t s_buffer;
static volatile int s_buffer_msg_id = -1;

/* Досылка буфера: одно показание раз в 1,5 с — вместе с признаком живости
 * и текущими показаниями меньше 1 сообщения в секунду, предела частоты
 * слушателя устройств (deploy/emqx/emqx.conf, messages_rate). 240
 * показаний досылаются за 6 минут. */
#define BUFFER_DRAIN_PERIOD_US 1500000
#define BUFFER_ACK_TIMEOUT_MS 10000

static EventGroupHandle_t state;
static esp_mqtt_client_handle_t mqtt;
static char topic_telemetry[96];
static char topic_heartbeat[96];
static char topic_commands[96];
static char topic_command_ack[104];

/* Интервал передачи показаний (FR-18): по умолчанию из конфигурации
 * сборки, меняет команда платформы (R1.2.3) и сохраняется в NVS — после
 * перезагрузки устройство продолжает с подтверждённым значением. */
static volatile int s_interval_sec = CONFIG_ALVEOLA_TELEMETRY_INTERVAL_SEC;
#define NS_CFG "cfg"

/* Заводская идентичность и действующий операционный сертификат. Клиент
 * MQTT держит указатели на буферы op: смена сертификата — под
 * mqtt_lock, с перезапуском клиента (rotate_if_due). */
static identity_t factory;
static opcert_t op;
static SemaphoreHandle_t mqtt_lock;

extern const char server_root_pem[] asm("_binary_server_root_crt_start");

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

static void interval_load(void)
{
    nvs_handle_t h;
    int32_t v = 0;
    if (nvs_open(NS_CFG, NVS_READONLY, &h) == ESP_OK) {
        if (nvs_get_i32(h, "interval", &v) == ESP_OK && v >= ALVEOLA_INTERVAL_MIN_SEC && v <= ALVEOLA_INTERVAL_MAX_SEC) {
            s_interval_sec = v;
        }
        nvs_close(h);
    }
}

static esp_err_t interval_save(int v)
{
    nvs_handle_t h;
    esp_err_t err = nvs_open(NS_CFG, NVS_READWRITE, &h);
    if (err == ESP_OK) {
        err = nvs_set_i32(h, "interval", v);
        if (err == ESP_OK) {
            err = nvs_commit(h);
        }
        nvs_close(h);
    }
    return err;
}

/* on_command — команда платформы (devices/{id}/commands, FR-19):
 * решение, применение и подтверждение (FR-19a). Повторная доставка той
 * же команды (QoS 1, повтор платформы при переподключении) применяет её
 * ещё раз и подтверждает снова — команды идемпотентны. Публикация — тем
 * же клиентом из обработчика события, без mqtt_lock: задача, держащая
 * замок, останавливает клиент и ждёт завершения этого обработчика. */
static void on_command(esp_mqtt_client_handle_t client, const char *payload, int len)
{
    char json[512];
    if (len <= 0 || len >= (int)sizeof json) {
        ESP_LOGW(TAG, "команда отброшена: длина %d", len);
        return;
    }
    memcpy(json, payload, (size_t)len);
    json[len] = '\0';
    alveola_command_t c;
    if (alveola_parse_command(json, &c) != ALVEOLA_OK) {
        ESP_LOGW(TAG, "команда не разбирается: %s", json);
        return;
    }
    int interval = 0;
    const char *err = alveola_command_decide(&c, now_ms(), &interval);
    if (err == NULL) {
        if (interval_save(interval) != ESP_OK) {
            err = "NVS_WRITE";
        } else {
            s_interval_sec = interval;
            ESP_LOGI(TAG, "команда %s: интервал показаний %d с", c.command_id, interval);
        }
    }
    if (err != NULL) {
        ESP_LOGW(TAG, "команда %s отклонена: %s", c.command_id, err);
    }
    char ack[192];
    int n = alveola_command_ack_json(ack, sizeof ack, c.command_id, err, s_interval_sec);
    if (n > 0 && esp_mqtt_client_publish(client, topic_command_ack, ack, n, 1, 0) < 0) {
        ESP_LOGW(TAG, "подтверждение команды не принято клиентом");
    }
}

static void mqtt_event(void *arg, esp_event_base_t base, int32_t id, void *data)
{
    esp_mqtt_event_handle_t ev = data;
    switch ((esp_mqtt_event_id_t)id) {
    case MQTT_EVENT_CONNECTED:
        ESP_LOGI(TAG, "MQTT: подключено к %s", op.mqtt_uri);
        /* Подписка на команды — после КАЖДОГО подключения: сессия новая
         * (клиент пересоздаётся и при ротации сертификата), брокер
         * подписок не помнит; недоставленные команды хранит платформа и
         * повторяет при возврате на связь (R1.2.3). */
        if (esp_mqtt_client_subscribe(ev->client, topic_commands, 1) < 0) {
            ESP_LOGW(TAG, "MQTT: подписка на команды не отправлена");
        }
        xEventGroupSetBits(state, MQTT_CONNECTED_BIT);
        break;
    case MQTT_EVENT_DATA:
        /* Тело команды короткое (≈150 байт) и приходит одним событием. */
        if (ev->current_data_offset == 0 && ev->data_len == ev->total_data_len &&
            ev->topic_len == (int)strlen(topic_commands) && strncmp(ev->topic, topic_commands, (size_t)ev->topic_len) == 0) {
            on_command(ev->client, ev->data, ev->data_len);
        }
        break;
    case MQTT_EVENT_DISCONNECTED:
        xEventGroupClearBits(state, MQTT_CONNECTED_BIT);
        ESP_LOGW(TAG, "MQTT: отключено, клиент переподключится сам");
        break;
    case MQTT_EVENT_PUBLISHED:
        ESP_LOGD(TAG, "MQTT: брокер подтвердил msg_id=%d", ev->msg_id);
        if (ev->msg_id == s_buffer_msg_id) {
            xEventGroupSetBits(state, BUFFER_ACK_BIT);
        }
        /* Первая подтверждённая публикация после загрузки нового образа —
         * самопроверка пройдена: mTLS к брокеру, сертификат принят, hook
         * разрешает публикации (R1.0.3, раздел 4.6.1). */
        ota_on_published();
        break;
    case MQTT_EVENT_ERROR:
        /* Отказ — CONNACK с кодом причины (MQTT 5): 0x8A — идентификатор
         * запрещён (сертификат отозван при отвязке, R1.1.5); 0x89 — брокер
         * ещё завершает прежнюю регистрацию клиента (EMQX с 5.8.8, R2.3.1):
         * это не отзыв, клиент повторит подключение сам. Отказ TLS
         * «revoked certificate» — ошибка транспорта. */
        if (ev->error_handle->error_type == MQTT_ERROR_TYPE_CONNECTION_REFUSED) {
            if (alveola_connack_temporary((unsigned)ev->error_handle->connect_return_code)) {
                ESP_LOGW(TAG, "MQTT: брокер временно занят, код 0x%x — подключение будет повторено",
                         ev->error_handle->connect_return_code);
            } else {
                ESP_LOGE(TAG, "MQTT: брокер отверг подключение, код 0x%x — устройство отвязано либо сертификат отозван",
                         ev->error_handle->connect_return_code);
            }
        } else {
            ESP_LOGE(TAG, "MQTT: ошибка транспорта (TLS: сертификат отозван или истёк?)");
        }
        break;
    default:
        break;
    }
}

/* mqtt_stop останавливает клиент (вызывается под mqtt_lock). */
static void mqtt_stop(void)
{
    if (mqtt != NULL) {
        esp_mqtt_client_stop(mqtt);
        esp_mqtt_client_destroy(mqtt);
        mqtt = NULL;
        xEventGroupClearBits(state, MQTT_CONNECTED_BIT);
    }
}

/* mqtt_start подключается к брокеру по mTLS операционным сертификатом op
 * (вызывается под mqtt_lock). */
static void mqtt_start(void)
{
    snprintf(topic_telemetry, sizeof topic_telemetry, "devices/%s/telemetry", factory.device_id);
    snprintf(topic_heartbeat, sizeof topic_heartbeat, "devices/%s/heartbeat", factory.device_id);
    snprintf(topic_commands, sizeof topic_commands, "devices/%s/commands", factory.device_id);
    snprintf(topic_command_ack, sizeof topic_command_ack, "devices/%s/commands/ack", factory.device_id);
    esp_mqtt_client_config_t cfg = {
        .broker = {
            .address.uri = op.mqtt_uri,
            /* Сертификат брокера mqtt.<домен> — от центра серверов под
             * корнем серверов (R1.1.1). */
            .verification.certificate = server_root_pem,
        },
        /* Аутентификация — только сертификат (R1.1.4): пароля нет,
         * идентификатор клиента брокер подставляет из CN. */
        .credentials = {
            .client_id = factory.device_id,
            .authentication = {
                .certificate = op.chain_pem,
                .key = op.key_pem,
            },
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

/* unix_now — время по часам устройства, с UTC; -1 — не синхронизированы. */
static int64_t unix_now(void)
{
    int64_t ms = now_ms();
    return ms < 0 ? -1 : ms / 1000;
}

/* obtain — операционный сертификат: из NVS либо первичным выпуском
 * (нет сертификата, истёк). Повторяет с отсрочкой до успеха: без
 * сертификата устройству делать нечего. 409 у первичного выпуска —
 * привязанное устройство уже получало сертификат: выпуск только после
 * сброса поддержкой (TC-FR13-03), поэтому повтор реже. */
static void obtain(void)
{
    if (opcert_load(&op) == ESP_OK) {
        int64_t now = unix_now();
        if (now < 0 || now < op.expires_at) {
            return;
        }
        ESP_LOGW(TAG, "операционный сертификат истёк — первичный выпуск заново");
        opcert_free(&op);
    }
    for (int attempt = 0;; attempt++) {
        esp_err_t err = opcert_bootstrap(&factory, &op);
        if (err == ESP_OK) {
            return;
        }
        int wait_sec = err == OPCERT_ERR_CONFLICT ? 3600 : (attempt < 5 ? 30 << attempt : 1800);
        ESP_LOGE(TAG, "первичный выпуск не удался (%s), повтор через %d с", esp_err_to_name(err), wait_sec);
        vTaskDelay(pdMS_TO_TICKS((uint32_t)wait_sec * 1000));
    }
}

/* rotate_if_due — ротация за 14 суток до истечения (FR-17c). 401 —
 * сертификат отозван или истёк: первичный выпуск по заводскому. Новый
 * сертификат заменяет op с перезапуском клиента MQTT, если он работает. */
static void rotate_if_due(void)
{
    int64_t now = unix_now();
    if (now < 0 || !alveola_rotation_due(op.expires_at, now)) {
        return;
    }
    ESP_LOGI(TAG, "до истечения сертификата не больше 14 суток — ротация");
    opcert_t next = {0};
    esp_err_t err = opcert_rotate(&factory, &op, &next);
    if (err == OPCERT_ERR_UNAUTHORIZED) {
        ESP_LOGW(TAG, "сертификат не принят точкой входа — первичный выпуск по заводскому");
        err = opcert_bootstrap(&factory, &next);
    }
    if (err != ESP_OK) {
        ESP_LOGW(TAG, "ротация не удалась (%s), следующая попытка — при следующей проверке", esp_err_to_name(err));
        opcert_free(&next);
        return;
    }
    /* Переключение: прежняя сессия закрывается самим устройством, новая —
     * с новым сертификатом; первая публикация подтверждает его, и
     * платформа отзывает прежний (SUPERSEDED, R1.1.6). */
    xSemaphoreTake(mqtt_lock, portMAX_DELAY);
    bool running = mqtt != NULL;
    mqtt_stop();
    opcert_free(&op);
    op = next;
    if (running) {
        mqtt_start();
    }
    xSemaphoreGive(mqtt_lock);
}

/* cert_task проверяет срок сертификата раз в CONFIG_ALVEOLA_ROTATION_CHECK_HOURS. */
static void cert_task(void *arg)
{
    for (;;) {
        vTaskDelay(pdMS_TO_TICKS((uint32_t)CONFIG_ALVEOLA_ROTATION_CHECK_HOURS * 3600 * 1000));
        rotate_if_due();
    }
}

/* publish — QoS 1: брокер подтверждает приём (PUBACK). Без связи
 * сообщение не ставится в очередь клиента: показания при потере связи
 * копит буфер задачи показаний (R1.2.4), признак живости не копится. */
static void publish(const char *topic, const char *body, int len)
{
    xSemaphoreTake(mqtt_lock, portMAX_DELAY);
    if (mqtt == NULL || (xEventGroupGetBits(state) & MQTT_CONNECTED_BIT) == 0) {
        ESP_LOGW(TAG, "нет связи с брокером, сообщение в %s пропущено", topic);
    } else if (esp_mqtt_client_publish(mqtt, topic, body, len, 1, 0) < 0) {
        ESP_LOGW(TAG, "публикация в %s не принята клиентом", topic);
    }
    xSemaphoreGive(mqtt_lock);
}

/* drain_one досылает самое старое показание буфера с отметкой «из
 * буфера» и извлекает его, только когда брокер подтвердил публикацию
 * (PUBACK): обрыв посреди досылки показание не теряет — оно уйдёт снова
 * (повтор безвреден: показание с тем же measured_at, R1.2.4). */
static void drain_one(void)
{
    alveola_buffered_t item;
    if (!alveola_buffer_peek(&s_buffer, &item)) {
        return;
    }
    char body[192];
    int n = alveola_telemetry_json(body, sizeof body, &item.reading, item.measured_at_ms, ota_running_version(), true);
    if (n <= 0) {
        alveola_buffer_pop(&s_buffer);
        return;
    }
    xEventGroupClearBits(state, BUFFER_ACK_BIT);
    xSemaphoreTake(mqtt_lock, portMAX_DELAY);
    int id = -1;
    if (mqtt != NULL && (xEventGroupGetBits(state) & MQTT_CONNECTED_BIT) != 0) {
        id = esp_mqtt_client_publish(mqtt, topic_telemetry, body, n, 1, 0);
        s_buffer_msg_id = id;
    }
    xSemaphoreGive(mqtt_lock);
    if (id < 0) {
        return;
    }
    EventBits_t bits = xEventGroupWaitBits(state, BUFFER_ACK_BIT, pdTRUE, pdTRUE, pdMS_TO_TICKS(BUFFER_ACK_TIMEOUT_MS));
    s_buffer_msg_id = -1;
    if ((bits & BUFFER_ACK_BIT) != 0) {
        alveola_buffer_pop(&s_buffer);
        if (alveola_buffer_count(&s_buffer) == 0) {
            ESP_LOGI(TAG, "буфер показаний дослан полностью");
        }
    }
}

static void telemetry_task(void *arg)
{
    alveola_reading_t last = {0};
    bool have = false;
    int64_t last_send_us = 0, last_read_us = 0, last_drain_us = 0;
    bool sent = false;
    alveola_buffer_init(&s_buffer);
    for (;;) {
        int64_t now_us = esp_timer_get_time();
        /* Датчик меряет раз в 5 с. */
        if (last_read_us == 0 || now_us - last_read_us >= 5000000) {
            last_read_us = now_us;
            alveola_reading_t r;
            esp_err_t err = scd41_read(&r);
            if (err == ESP_OK) {
                last = r;
                have = true;
            } else if (err != ESP_ERR_NOT_FINISHED) {
                ESP_LOGW(TAG, "SCD41: %s", esp_err_to_name(err));
            }
        }
        bool online = (xEventGroupGetBits(state) & MQTT_CONNECTED_BIT) != 0;
        /* Отправляется последнее измерение; интервал читается на каждом
         * шаге: команда смены интервала действует со следующей передачи. */
        const int64_t interval_us = (int64_t)s_interval_sec * 1000000;
        if (have && (!sent || now_us - last_send_us >= interval_us)) {
            if (online) {
                char body[192];
                int n = alveola_telemetry_json(body, sizeof body, &last, now_ms(), ota_running_version(), false);
                if (n > 0) {
                    publish(topic_telemetry, body, n);
                    ESP_LOGI(TAG, "показание: %s", body);
                }
            } else {
                /* Нет связи — в буфер (FR-18b): показание дойдёт с
                 * отметкой «из буфера» и временем измерения. */
                alveola_buffer_push(&s_buffer, &last, now_ms());
                ESP_LOGW(TAG, "нет связи: показание в буфере (%u, вытеснено %" PRIu32 ")",
                         (unsigned)alveola_buffer_count(&s_buffer), s_buffer.dropped);
            }
            last_send_us = now_us;
            sent = true;
        }
        if (online && alveola_buffer_count(&s_buffer) > 0 && now_us - last_drain_us >= BUFFER_DRAIN_PERIOD_US) {
            last_drain_us = now_us;
            drain_one();
        }
        vTaskDelay(pdMS_TO_TICKS(500));
    }
}

static void heartbeat_task(void *arg)
{
    for (;;) {
        wifi_ap_record_t ap;
        int rssi = esp_wifi_sta_get_ap_info(&ap) == ESP_OK ? ap.rssi : 0;
        char body[160];
        int n = alveola_heartbeat_json(body, sizeof body, now_ms(), ota_running_version(),
                                       esp_timer_get_time() / 1000000, rssi);
        if (n > 0) {
            publish(topic_heartbeat, body, n);
        }
        vTaskDelay(pdMS_TO_TICKS(HEARTBEAT_PERIOD_SEC * 1000));
    }
}

/* ota_credentials — копия действующего сертификата для задачи OTA: op
 * меняется при ротации под mqtt_lock. */
static void ota_credentials(char **chain_pem, char **key_pem)
{
    xSemaphoreTake(mqtt_lock, portMAX_DELAY);
    *chain_pem = op.chain_pem != NULL ? strdup(op.chain_pem) : NULL;
    *key_pem = op.key_pem != NULL ? strdup(op.key_pem) : NULL;
    xSemaphoreGive(mqtt_lock);
}

/* ota_before_restart — штатное отключение от брокера перед перезагрузкой
 * в новый образ (R1.2.5): esp_mqtt_client_stop шлёт DISCONNECT и закрывает
 * соединение, и брокер сообщает отключение со стороны устройства (normal
 * или ssl_closed), которое Device Runtime считает штатным — с 10-минутным
 * сроком возврата, без тревоги. Перезагрузка без закрытия соединения
 * выглядела бы для брокера потерей связи (keepalive_timeout). */
static void ota_before_restart(void)
{
    xSemaphoreTake(mqtt_lock, portMAX_DELAY);
    mqtt_stop();
    xSemaphoreGive(mqtt_lock);
}

void app_main(void)
{
    /* В сборке партии NVS зашифрован ключами из раздела nvs_keys
     * (CONFIG_NVS_ENCRYPTION, схема на Flash Encryption): nvs_flash_init
     * создаёт их при первом запуске. */
    esp_err_t err = nvs_flash_init();
    if (err == ESP_ERR_NVS_NO_FREE_PAGES || err == ESP_ERR_NVS_NEW_VERSION_FOUND) {
        ESP_ERROR_CHECK(nvs_flash_erase());
        err = nvs_flash_init();
    }
    ESP_ERROR_CHECK(err);
    /* Новый образ после обновления по воздуху ждёт самопроверки; откат —
     * отчёт серверу (R1.2.2). */
    ota_boot();
    err = identity_load(&factory);
    if (err == ESP_ERR_NOT_FOUND) {
        /* Не подготовлено: станция производства (R1.0.3, раздел 4.4, шаг 8). */
        ESP_ERROR_CHECK(identity_provision());
        return;
    }
    ESP_ERROR_CHECK(err);
    interval_load();
    ESP_LOGI(TAG, "устройство %s, прошивка %s, интервал показаний %d с", factory.device_id, ota_running_version(),
             s_interval_sec);
    state = xEventGroupCreate();
    mqtt_lock = xSemaphoreCreateMutex();
    ESP_ERROR_CHECK(scd41_init(CONFIG_ALVEOLA_I2C_SDA_GPIO, CONFIG_ALVEOLA_I2C_SCL_GPIO));
    wifi_start();
    xEventGroupWaitBits(state, WIFI_CONNECTED_BIT, pdFALSE, pdTRUE, portMAX_DELAY);
    time_sync();
    obtain();
    rotate_if_due();
    xSemaphoreTake(mqtt_lock, portMAX_DELAY);
    mqtt_start();
    xSemaphoreGive(mqtt_lock);
    xTaskCreate(telemetry_task, "telemetry", 4096, NULL, 5, NULL);
    xTaskCreate(heartbeat_task, "heartbeat", 3072, NULL, 4, NULL);
    /* Ротация порождает ключ RSA-3072 — стек как у главной задачи. */
    xTaskCreate(cert_task, "cert", 12288, NULL, 3, NULL);
    ota_start(ota_credentials, ota_before_restart, state, MQTT_CONNECTED_BIT);
}
