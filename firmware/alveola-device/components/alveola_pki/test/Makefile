# Тест alveola_pki на машине разработчика (R1.1.7): make -C test.
# mbedTLS — та же версия, что в ESP-IDF 5.5.5 (3.6.6): архив выпуска
# скачивается один раз в build/ и сверяется по SHA-256; без сети —
# MBEDTLS_DIR=<каталог исходников mbedTLS 3.6.6> (например,
# $IDF_PATH/components/mbedtls/mbedtls в образе espressif/idf:v5.5.5).
CC      ?= cc
CFLAGS  ?= -std=c11 -O2 -Wall -Wextra -Werror -Wpedantic -Wformat=2 -Wconversion -Wno-sign-conversion
SRC_DIR := ..
BUILD   := build

MBEDTLS_VERSION := 3.6.6
MBEDTLS_SHA256  := 8fb65fae8dcae5840f793c0a334860a411f884cc537ea290ce1c52bb64ca007a
MBEDTLS_URL     := https://github.com/Mbed-TLS/mbedtls/releases/download/mbedtls-$(MBEDTLS_VERSION)/mbedtls-$(MBEDTLS_VERSION).tar.bz2
MBEDTLS_DIR     ?= $(BUILD)/mbedtls-$(MBEDTLS_VERSION)

.PHONY: test clean
test: $(BUILD)/pki_test
	$(BUILD)/pki_test

$(BUILD)/mbedtls-$(MBEDTLS_VERSION)/include/mbedtls/version.h:
	@mkdir -p $(BUILD)
	curl -sSfL -o $(BUILD)/mbedtls.tar.bz2 $(MBEDTLS_URL)
	echo "$(MBEDTLS_SHA256)  $(BUILD)/mbedtls.tar.bz2" | shasum -a 256 -c -
	tar -xjf $(BUILD)/mbedtls.tar.bz2 -C $(BUILD)

# Библиотека — своими флагами: предупреждения -Wconversion в коде mbedTLS
# не наши.
$(BUILD)/libmbedtls.a: $(MBEDTLS_DIR)/include/mbedtls/version.h
	@mkdir -p $(BUILD)/obj
	cd $(BUILD)/obj && for f in $(abspath $(MBEDTLS_DIR))/library/*.c; do \
		$(CC) -std=c99 -O2 -w -I$(abspath $(MBEDTLS_DIR))/include -I$(abspath $(MBEDTLS_DIR))/library -c $$f || exit 1; \
	done
	ar rcs $@ $(BUILD)/obj/*.o

$(BUILD)/pki_test: pki_test.c $(SRC_DIR)/alveola_pki.c $(SRC_DIR)/include/alveola_pki.h $(BUILD)/libmbedtls.a
	$(CC) $(CFLAGS) -I$(SRC_DIR)/include -isystem $(MBEDTLS_DIR)/include -o $@ pki_test.c $(SRC_DIR)/alveola_pki.c $(BUILD)/libmbedtls.a

clean:
	rm -rf $(BUILD)
