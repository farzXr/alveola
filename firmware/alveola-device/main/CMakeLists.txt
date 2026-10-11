idf_component_register(SRCS "main.c" "scd41.c"
                       INCLUDE_DIRS "."
                       REQUIRES alveola_core esp_wifi esp_netif esp_event nvs_flash mqtt esp_driver_i2c esp_timer)
