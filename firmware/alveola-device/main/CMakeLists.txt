# Корень серверов встраивается в образ (main/certs/README.md): без него
# устройство не проверит ни точку входа, ни брокер.
set(server_root "${CMAKE_CURRENT_LIST_DIR}/certs/server-root.crt")
if(NOT EXISTS "${server_root}")
    message(FATAL_ERROR "нет ${server_root}: корень серверов кладёт make firmware-build (SERVER_ROOT=…)")
endif()

idf_component_register(SRCS "main.c" "scd41.c" "identity.c" "opcert.c" "ota.c"
                       INCLUDE_DIRS "."
                       EMBED_TXTFILES "certs/server-root.crt"
                       REQUIRES alveola_core alveola_pki esp_wifi esp_netif esp_event nvs_flash mqtt
                                esp_driver_i2c esp_driver_uart esp_timer esp_http_client esp-tls mbedtls efuse
                                esp_hw_support app_update bootloader_support esp_app_format)
