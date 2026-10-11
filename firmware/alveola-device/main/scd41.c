/*
 * Обмен с SCD41 (datasheet SCD4x, раздел 3): команда — 2 байта старшим
 * вперёд; ответ — слова по 2 байта с байтом CRC после каждого.
 */
#include "scd41.h"

#include "driver/i2c_master.h"
#include "esp_check.h"
#include "esp_log.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"

static const char *TAG = "scd41";

/* Предел ожидания одной операции на шине. */
#define I2C_TIMEOUT_MS 100

static i2c_master_dev_handle_t dev;

static esp_err_t command(uint16_t cmd)
{
    uint8_t buf[2] = {(uint8_t)(cmd >> 8), (uint8_t)(cmd & 0xFF)};
    return i2c_master_transmit(dev, buf, sizeof buf, I2C_TIMEOUT_MS);
}

/* read — команда, пауза на её выполнение, чтение ответа длиной len. */
static esp_err_t read_cmd(uint16_t cmd, uint8_t *out, size_t len)
{
    esp_err_t err = command(cmd);
    if (err != ESP_OK) {
        return err;
    }
    vTaskDelay(pdMS_TO_TICKS(2)); /* время выполнения — 1 мс (datasheet, табл. 9) */
    return i2c_master_receive(dev, out, len, I2C_TIMEOUT_MS);
}

esp_err_t scd41_init(int sda_gpio, int scl_gpio)
{
    i2c_master_bus_config_t bus_cfg = {
        .i2c_port = I2C_NUM_0,
        .sda_io_num = sda_gpio,
        .scl_io_num = scl_gpio,
        .clk_source = I2C_CLK_SRC_DEFAULT,
        .glitch_ignore_cnt = 7,
        /* Плата-адаптер SCD41 имеет свои подтяжки; внутренние —
         * подстраховка для голого датчика на макетной плате. */
        .flags.enable_internal_pullup = true,
    };
    i2c_master_bus_handle_t bus;
    ESP_RETURN_ON_ERROR(i2c_new_master_bus(&bus_cfg, &bus), TAG, "шина I2C");

    i2c_device_config_t dev_cfg = {
        .dev_addr_length = I2C_ADDR_BIT_LEN_7,
        .device_address = SCD4X_I2C_ADDR,
        .scl_speed_hz = 100000,
    };
    ESP_RETURN_ON_ERROR(i2c_master_bus_add_device(bus, &dev_cfg, &dev), TAG, "датчик на шине");

    /* После перезагрузки контроллера датчик может продолжать
     * периодическое измерение: в этом режиме он не принимает почти
     * никаких команд. Сначала остановка (500 мс), потом запуск. */
    command(SCD4X_CMD_STOP_PERIODIC);
    vTaskDelay(pdMS_TO_TICKS(500));
    ESP_RETURN_ON_ERROR(command(SCD4X_CMD_START_PERIODIC), TAG, "запуск измерения");
    ESP_LOGI(TAG, "периодическое измерение запущено, первое — через 5 с");
    return ESP_OK;
}

esp_err_t scd41_read(alveola_reading_t *out)
{
    uint8_t status[3];
    ESP_RETURN_ON_ERROR(read_cmd(SCD4X_CMD_GET_DATA_READY, status, sizeof status), TAG, "готовность");
    bool ready = false;
    if (alveola_scd4x_data_ready(status, &ready) != ALVEOLA_OK) {
        return ESP_ERR_INVALID_CRC;
    }
    if (!ready) {
        return ESP_ERR_NOT_FINISHED;
    }
    uint8_t raw[SCD4X_MEASUREMENT_LEN];
    ESP_RETURN_ON_ERROR(read_cmd(SCD4X_CMD_READ_MEASUREMENT, raw, sizeof raw), TAG, "измерение");
    switch (alveola_scd4x_decode(raw, out)) {
    case ALVEOLA_OK:
        return ESP_OK;
    case ALVEOLA_ERR_NO_DATA:
        return ESP_ERR_NOT_FINISHED;
    default:
        return ESP_ERR_INVALID_CRC;
    }
}
