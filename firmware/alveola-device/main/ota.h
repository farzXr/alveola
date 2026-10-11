/*
 * Обновление прошивки по воздуху (R1.2.2; FR-19b, US-307; решение ОВ-10,
 * R1.0.3, раздел 4.6): проверка обновления на сервере OTA точки входа
 * устройств (R1.2.1) по mTLS операционным сертификатом, загрузка образа
 * в неактивную партицию A/B, переключение и перезагрузка; после
 * перезагрузки — самопроверка (подключение к брокеру и подтверждённая
 * публикация) и подтверждение образа, иначе загрузчик откатывает его.
 * Результат — отчёт серверу.
 */
#pragma once

#include "freertos/FreeRTOS.h"
#include "freertos/event_groups.h"

/* Копия действующего операционного сертификата и ключа (PEM, в куче;
 * освобождает вызывающий): main берёт её под mqtt_lock — сертификат
 * меняется при ротации. */
typedef void (*ota_credentials_fn)(char **chain_pem, char **key_pem);

/* Перед перезагрузкой в новый образ: штатное отключение от брокера
 * (DISCONNECT — брокер сообщает «чистое отключение», R1.2.5). */
typedef void (*ota_restart_fn)(void);

/* Решение после загрузки: вызывается после nvs_flash_init до сети. */
void ota_boot(void);

/* Версия работающего образа (PROJECT_VER из esp_app_desc_t): в показаниях,
 * признаке живости и проверке обновления. */
const char *ota_running_version(void);

/* Брокер подтвердил публикацию (MQTT_EVENT_PUBLISHED): первая после
 * загрузки нового образа завершает самопроверку — образ подтверждается. */
void ota_on_published(void);

/* Запускает задачу OTA: ждёт связи с брокером (бит mqtt_bit группы
 * state), отправляет отложенный отчёт и раз в
 * CONFIG_ALVEOLA_OTA_CHECK_HOURS проверяет обновление. */
void ota_start(ota_credentials_fn creds, ota_restart_fn before_restart, EventGroupHandle_t state, EventBits_t mqtt_bit);
