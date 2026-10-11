// Package port — публичная граница модуля telemetry/ingestion (контекст «Telemetry Ingestion»):
// входящие интерфейсы, повторяющие события шины (gRPC-сервиса у модуля нет),
// и типы публикуемых событий в events.go. Другие модули импортируют
// только этот пакет (go-module-structure.md, раздел 2.1;
// 00-conventions.md, раздел 2.2).
package port
