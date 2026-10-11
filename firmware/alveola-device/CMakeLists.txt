# Прошивка тестового устройства Alveola (R0.3.10, поток П): ESP32-S3,
# ESP-IDF 5.x (решение ОВ-10), датчик Sensirion SCD41 (R0.0.6).
# Сборка: idf.py set-target esp32s3 && idf.py menuconfig && idf.py build
cmake_minimum_required(VERSION 3.16)
# Версия прошивки (R1.2.2): esp_app_desc_t.version образа — её сервер OTA
# берёт из образа при публикации (запрет понижения) и с ней устройство
# проверяет обновление; она же — firmware_version показаний. Только
# MAJOR.MINOR.PATCH; повышается в каждом выпуске (R1.0.3, раздел 4.6.1).
# Испытания на плате собирают другие версии: idf.py -D PROJECT_VER=0.3.1
# (make firmware-build FIRMWARE_IDF_ARGS='-D PROJECT_VER=0.3.1').
if(NOT DEFINED PROJECT_VER)
    set(PROJECT_VER "0.3.0")
endif()
include($ENV{IDF_PATH}/tools/cmake/project.cmake)
project(alveola-device)
