// Команда alveola — единственный исполняемый файл платформы на R0–R1:
// все модули домена работают в одном процессе (go-module-structure.md,
// раздел 1).
//
// Сейчас это заготовка: она только сообщает версию сборки. Разделение
// main/run, загрузка конфигурации, Wire-инжектор и корректная остановка
// по SIGTERM появляются в задаче R0.2.3.
package main

import (
	"fmt"
	"os"
)

// version подставляется при сборке: -ldflags "-X main.version=<версия>"
// (цель make bin и Dockerfile). Значение по умолчанию означает локальную
// сборку без метаданных.
var version = "dev"

func main() {
	if _, err := fmt.Fprintf(os.Stdout, "alveola %s\n", version); err != nil {
		os.Exit(1)
	}
}
