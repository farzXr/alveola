/*
 * Датчик Sensirion SCD41 на шине I2C (R0.0.6): периодическое измерение
 * раз в 5 с. Разбор ответа — компонент alveola_core.
 */
#pragma once

#include "alveola_core.h"
#include "esp_err.h"

/* Инициализирует шину и датчик, запускает периодическое измерение. */
esp_err_t scd41_init(int sda_gpio, int scl_gpio);

/* Читает измерение, если оно готово. ESP_ERR_NOT_FINISHED — новых данных
 * ещё нет; ESP_ERR_INVALID_CRC — помеха на шине. */
esp_err_t scd41_read(alveola_reading_t *out);
