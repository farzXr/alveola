# Компонент ESP-IDF без зависимостей от IDF: логика, проверяемая на
# машине разработчика (test/, make -C test).
idf_component_register(SRCS "alveola_core.c" "enroll.c" "ota.c" "command.c" "buffer.c"
                       INCLUDE_DIRS "include")
