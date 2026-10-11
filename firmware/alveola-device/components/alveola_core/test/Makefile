# Тест alveola_core на машине разработчика (R0.3.10): make -C test.
# Компилятор — системный cc (clang на macOS, gcc на Linux); ESP-IDF не
# нужен. Предупреждения — ошибки: в прошивке их тоже не должно быть.
CC      ?= cc
CFLAGS  ?= -std=c11 -O2 -Wall -Wextra -Werror -Wpedantic -Wformat=2 -Wconversion -Wno-sign-conversion
SRC_DIR := ..
BUILD   := build

.PHONY: test clean
test: $(BUILD)/host_test
	$(BUILD)/host_test

$(BUILD)/host_test: host_test.c enroll_test.c $(SRC_DIR)/alveola_core.c $(SRC_DIR)/enroll.c $(SRC_DIR)/include/alveola_core.h golden_telemetry.json golden_heartbeat.json golden_bootstrap_response.json
	@mkdir -p $(BUILD)
	$(CC) $(CFLAGS) -I$(SRC_DIR)/include -DGOLDEN_DIR='"$(CURDIR)"' -o $@ host_test.c enroll_test.c $(SRC_DIR)/alveola_core.c $(SRC_DIR)/enroll.c -lm

clean:
	rm -rf $(BUILD)
