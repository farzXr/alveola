# Прошивка тестового устройства Alveola (R0.3.10, поток П): ESP32-S3,
# ESP-IDF 5.x (решение ОВ-10), датчик Sensirion SCD41 (R0.0.6).
# Сборка: idf.py set-target esp32s3 && idf.py menuconfig && idf.py build
cmake_minimum_required(VERSION 3.16)
include($ENV{IDF_PATH}/tools/cmake/project.cmake)
project(alveola-device)
