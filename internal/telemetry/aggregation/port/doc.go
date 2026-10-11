// Package port — публичная граница модуля telemetry/aggregation (контекст «Telemetry Aggregation»):
// входящие интерфейсы, повторяющие alveola.aggregation.v1.TelemetryAggregationService,
// и типы публикуемых событий в events.go. Другие модули импортируют
// только этот пакет (go-module-structure.md, раздел 2.1;
// 00-conventions.md, раздел 2.2).
package port
