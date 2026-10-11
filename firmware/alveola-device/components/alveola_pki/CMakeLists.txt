# Ключи, запросы на сертификат и операнды периферии DS устройства (R1.1.7)
# поверх mbedTLS: тот же код собирается в ESP-IDF и на машине разработчика
# (test/, make -C test — с mbedTLS той же версии, что в ESP-IDF 5.5.5).
idf_component_register(SRCS "alveola_pki.c"
                       INCLUDE_DIRS "include"
                       REQUIRES mbedtls)
